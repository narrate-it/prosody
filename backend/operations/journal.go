package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/ajent-social/amos/app/paiddispatch"
	"github.com/ajent-social/amos/app/publicationtx"
	"github.com/ajent-social/amos/jobs"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

// AttemptRecord is one durable app-owned settlement-journal row. The identity
// fields copy the disclosed paiddispatch.AttemptIdentityV1 BEFORE transport;
// observation fields are appended as the attempt proceeds. The journal is
// accounting/reconciliation evidence owned by Prosody, not an AMOS receipt,
// not native finality and not settlement proof.
type AttemptRecord struct {
	Seq                   int64
	AttemptID             uuid.UUID
	JobID                 uuid.UUID
	InstallationID        uuid.UUID
	ApplicationID         uuid.UUID
	Action                jobs.Action
	FenceToken            int64
	Attempt               int
	ReconciliationAttempt int
	RequestSHA256         [32]byte
	RegistrationSHA256    [32]byte
	RequestBytes          []byte
	DispatchDeadline      time.Time
	AdmittedAt            time.Time
	Outcome               string
	GenerationID          string
	RequestID             string
	ArtifactSHA256        string
	ChargedMicroUSD       int64
	ChargeBasis           string
	Settlement            string
	ReceiptJSON           []byte
	CommittedAt           *time.Time
}

// recordAttempt durably journals the disclosed admission identity and the exact
// canonical request bytes on its own committed connection BEFORE any paid
// transport. A crash after this write leaves the original identity recoverable
// for the queue's UNKNOWN/Reconcile semantics.
func (s *Service) recordAttempt(ctx context.Context, id paiddispatch.AttemptIdentityV1, request []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO public.app_paid_attempts
	 (attempt_id, job_id, installation_id, application_id, action, fence_token, attempt, reconciliation_attempt,
	  request_sha256, registration_sha256, request_bytes, dispatch_deadline, admitted_at)
	 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		id.AttemptID, id.JobID, id.InstallationID, id.ApplicationID, string(id.Action), id.FenceToken,
		id.Attempt, id.ReconciliationAttempt, id.RequestSHA256[:], id.RegistrationSHA256[:], request,
		id.DispatchDeadline, id.AdmittedAt)
	return err
}

// markOutcome records the provider attempt observation and conservative charge.
func (s *Service) markOutcome(ctx context.Context, attemptID uuid.UUID, outcome string, r provider.RewriteResult) error {
	_, err := s.db.ExecContext(ctx, `UPDATE public.app_paid_attempts
	 SET outcome=$2, generation_id=NULLIF($3,''), request_id=NULLIF($4,''), charged_micro_usd=$5,
	     charge_basis=NULLIF($6,''), updated_at=clock_timestamp()
	 WHERE attempt_id=$1`,
		attemptID, outcome, r.Outcome.GenerationID, r.Outcome.RequestID, r.ChargedMicroUSD, string(r.ChargeBasis))
	return err
}

// recordArtifact binds the durable content-addressed artifact to the attempt
// after the store's fsynced Put and BEFORE the queue transaction commits.
func (s *Service) recordArtifact(ctx context.Context, attemptID uuid.UUID, digest string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE public.app_paid_attempts
	 SET artifact_sha256=$2, updated_at=clock_timestamp() WHERE attempt_id=$1`, attemptID, digest)
	return err
}

// markSettlement records the provisional settlement transition. It is durable
// journal evidence; the queue fact itself stays provisional until the borrowed
// transaction's known COMMIT.
func (s *Service) markSettlement(ctx context.Context, attemptID uuid.UUID, settlement string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE public.app_paid_attempts
	 SET settlement=$2, updated_at=clock_timestamp() WHERE attempt_id=$1`, attemptID, settlement)
	return err
}

// recordObservation appends the free reconciliation observation. It never
// changes the original attempt identity.
func (s *Service) recordObservation(ctx context.Context, attemptID uuid.UUID, report ProbeReport) error {
	var cost sql.NullString
	if report.Cost != nil {
		cost = sql.NullString{String: report.Cost.TotalCostUSD.String(), Valid: true}
	}
	_, err := s.db.ExecContext(ctx, `UPDATE public.app_paid_attempts
	 SET observed_cost_usd=$2, updated_at=clock_timestamp() WHERE attempt_id=$1`, attemptID, cost)
	return err
}

// recordReceipt journals the committed StageReady/publication receipt AFTER the
// caller's own successful COMMIT. This is the application's committed-receipt
// record under caller-known COMMIT; it is not native F or an AMOS durable
// receipt, and it is never written before the commit succeeded.
func (s *Service) recordReceipt(ctx context.Context, attemptID uuid.UUID, receipt publicationtx.StageReadyReceiptV1, committedAt time.Time) error {
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE public.app_paid_attempts
	 SET settlement='succeeded', receipt=$2, committed_at=$3, updated_at=clock_timestamp()
	 WHERE attempt_id=$1`, attemptID, encoded, committedAt)
	return err
}

// latestAttempt loads the newest journaled attempt for one job. Only original
// Execute dispatches create rows; reconciliation rebinds the ORIGINAL row, so
// the latest row always carries the identity a Reconcile claim must reuse.
func (s *Service) latestAttempt(ctx context.Context, jobID uuid.UUID) (*AttemptRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT seq, attempt_id, job_id, installation_id, application_id, action,
	 fence_token, attempt, reconciliation_attempt, request_sha256, registration_sha256, request_bytes,
	 dispatch_deadline, admitted_at, outcome, generation_id, request_id, artifact_sha256, charged_micro_usd,
	 charge_basis, settlement, receipt, committed_at
	 FROM public.app_paid_attempts WHERE job_id=$1 ORDER BY seq DESC LIMIT 1`, jobID)
	var rec AttemptRecord
	var action, outcome, generation, requestID, artifact, basis, settlement sql.NullString
	var charged sql.NullInt64
	var requestSHA, registrationSHA []byte
	var receipt []byte
	var committed sql.NullTime
	err := row.Scan(&rec.Seq, &rec.AttemptID, &rec.JobID, &rec.InstallationID, &rec.ApplicationID, &action,
		&rec.FenceToken, &rec.Attempt, &rec.ReconciliationAttempt, &requestSHA, &registrationSHA, &rec.RequestBytes,
		&rec.DispatchDeadline, &rec.AdmittedAt, &outcome, &generation, &requestID, &artifact, &charged,
		&basis, &settlement, &receipt, &committed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(requestSHA) != 32 || len(registrationSHA) != 32 {
		return nil, ErrUnavailable
	}
	copy(rec.RequestSHA256[:], requestSHA)
	copy(rec.RegistrationSHA256[:], registrationSHA)
	rec.Action = jobs.Action(action.String)
	rec.Outcome = outcome.String
	rec.GenerationID = generation.String
	rec.RequestID = requestID.String
	rec.ArtifactSHA256 = artifact.String
	rec.ChargedMicroUSD = charged.Int64
	rec.ChargeBasis = basis.String
	rec.Settlement = settlement.String
	rec.ReceiptJSON = receipt
	if committed.Valid {
		rec.CommittedAt = &committed.Time
	}
	return &rec, nil
}
