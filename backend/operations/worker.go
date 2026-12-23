package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ajent-social/amos/app/paiddispatch"
	"github.com/ajent-social/amos/app/publicationtx"
	"github.com/ajent-social/amos/app/queueconsumption"
	"github.com/ajent-social/amos/app/workresolve"
	"github.com/ajent-social/amos/jobs"
	"github.com/ajent-social/amos/jobs/sqlstore"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

// Report is the copied outcome of one RunOne call. Every persistence fact it
// names is provisional until the disclosed commit; "published" means the
// caller's own COMMIT of the completion+publication transaction succeeded, not
// native finality. AttemptID is the ORIGINAL journaled identity for reconcile
// outcomes and zero when no admission happened. AudioJob is the follow-up
// audio job enqueued after a script publication when the intake declared an
// audio intent; it is zero when no chaining happened.
type Report struct {
	Processed bool
	JobID     uuid.UUID
	Kind      string
	Action    jobs.Action
	Outcome   string
	AttemptID uuid.UUID
	Receipt   *publicationtx.StageReadyReceiptV1
	AudioJob  uuid.UUID
}

// paidLane binds one single-stage paid registration to its budgeted transport
// call and its fenced publication write. Both paid lanes (script, audio) share
// the EXACT dispatch/journal/settlement composition below; only the canonical
// request codec, the transport call, the artifact kind and the app content +
// publication columns differ. A lane never advances a checkpoint-family stage
// and never substitutes for the native next-stage admission.
type paidLane struct {
	kind        string
	decl        *paiddispatch.DeclarationV1
	artifact    provider.Kind
	decode      func([]byte) error
	dispatch    func(ctx context.Context, key string, canonical []byte) (paidDispatch, error)
	publishInTx func(ctx context.Context, tx *sql.Tx, job jobs.Job, hold *sqlstore.LeaseHold, target publicationtx.TargetV1, digest string) (publicationtx.StageReadyReceiptV1, error)
}

// paidDispatch is the copied observation of one budgeted transport call. The
// artifact bytes are present only when usable; the manifest binds accounting
// evidence, never settlement proof.
type paidDispatch struct {
	outcome         provider.Outcome
	chargedMicroUSD int64
	chargeBasis     provider.ChargeBasis
	usable          bool
	artifact        []byte
	manifest        provider.Manifest
}

// RunOne claims at most one job through the public repository as the sole
// worker and drives one borrowed-transaction composition. It owns no loop,
// timer or retry scheduler; the caller drives repetition. Settlements that
// must be atomic with app writes (publication, UNKNOWN) are committed inside
// the composition; rollback paths fall back to the repository's existing
// generic resolution, which is the legacy settlement, NOT a record-family
// Resolve. The checkpoint-family plan lane still refuses at the provisional
// next-stage seam: AMOS #563 landed the settled admission, but its handle is
// minted only inside AMOS (the public settled constructor carries an internal
// admission type external modules cannot construct).
func (s *Service) RunOne(ctx context.Context) (Report, error) {
	if ctx == nil {
		return Report{}, ErrInvalid
	}
	job, found, err := s.store.Claim(ctx, s.owner, s.lease)
	if err != nil {
		return Report{}, err
	}
	if !found {
		return Report{}, nil
	}
	report := Report{Processed: true, JobID: job.ID, Kind: job.Kind, Action: job.Action}
	if job.Kind == KindScript {
		if err := s.resolveAgentPayload(ctx, &job); err != nil {
			return report, err
		}
	}
	switch {
	case job.Kind == KindPlan:
		err = s.advancePlan(ctx, job, &report)
	case job.Kind == KindScript && job.Action == jobs.ActionExecute:
		err = s.executePaid(ctx, job, &report, s.script)
	case job.Kind == KindScript && job.Action == jobs.ActionReconcile:
		err = s.reconcilePaid(ctx, job, &report, s.script)
	case job.Kind == KindAudio && job.Action == jobs.ActionExecute:
		err = s.executePaid(ctx, job, &report, s.audio)
	case job.Kind == KindAudio && job.Action == jobs.ActionReconcile:
		err = s.reconcilePaid(ctx, job, &report, s.audio)
	default:
		// Foreign kind or action: no write, no settlement. The lease expires
		// under the repository's own semantics.
		err = ErrUnavailable
	}
	if err != nil {
		return report, err
	}
	// Application-owned chaining: a script intake may declare an audio intent.
	// After the script publication's known COMMIT (and only then) the sole
	// worker submits the follow-up audio job as a FRESH application intake
	// against the published script. This is not a checkpoint-family stage
	// advance and grants no native next-stage authority; the audio job carries
	// its own registration, admission identity and fence. A chaining failure
	// never unpublishes the script: the manual audio intake remains available.
	if job.Kind == KindScript && report.Outcome == "published" {
		var payload paidPayload
		if jerr := json.Unmarshal(job.Payload, &payload); jerr == nil && payload.Audio != nil {
			sub, aerr := s.SubmitAudio(ctx, AudioRequest{
				Workspace: payload.WorkspaceID, ResourceID: payload.ResourceID,
				Model: payload.Audio.Model, Voice: payload.Audio.Voice,
				PromptTokens: payload.Audio.PromptTokens, MaxCompletionTokens: payload.Audio.MaxCompletionTokens,
				Price: provider.Price{
					PromptMicroUSDPerMillion:     payload.Audio.PromptPriceMicroUSDPerMillion,
					CompletionMicroUSDPerMillion: payload.Audio.CompletionPriceMicroUSDPerMillion,
				},
				Deadline: job.Deadline,
			})
			if aerr != nil {
				return report, fmt.Errorf("script published but audio intake failed: %w", aerr)
			}
			report.AudioJob = sub.Job.ID
		}
	}
	return report, nil
}

// borrow runs fn in one borrowed transaction. Every fn error rolls the whole
// transaction back; only a nil return commits. The commit error is returned
// unchanged: nothing downstream may treat a failed commit as durable.
func borrow(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func dbClock(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var at time.Time
	err := tx.QueryRowContext(ctx, `SELECT pg_catalog.clock_timestamp()`).Scan(&at)
	return at, err
}

// priorDecision names what a fresh Execute claim may do given the durable
// journal. A may-have-acted or received-but-uncommitted attempt must be
// reconciled under its ORIGINAL identity before any new paid call; a verified
// durable artifact is reused without a second dispatch.
type priorDecision int

const (
	priorFresh          priorDecision = iota // no prior effect: a new dispatch may be admitted
	priorReuse                               // durable artifact exists: verify and publish, no transport
	priorReconcileFirst                      // unresolved prior effect: record UNKNOWN, never re-dispatch
	priorRefuse                              // journal contradicts the intake: fail closed
)

func decidePrior(rec *AttemptRecord, digest [32]byte) priorDecision {
	if rec == nil {
		return priorFresh
	}
	if rec.RequestSHA256 != digest {
		return priorRefuse
	}
	if rec.ArtifactSHA256 != "" {
		return priorReuse
	}
	switch {
	case rec.Settlement == "no_effect", rec.Outcome == string(provider.NotDispatched):
		return priorFresh
	case rec.Settlement == "succeeded":
		return priorRefuse
	default:
		return priorReconcileFirst
	}
}

// executePaid composes the paid dispatch for one Execute claim on one lane.
func (s *Service) executePaid(ctx context.Context, job jobs.Job, report *Report, lane paidLane) error {
	var payload paidPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return ErrInvalid
	}
	if err := lane.decode(payload.Request); err != nil {
		return err
	}
	digest, err := lane.decl.DigestRequestV1(payload.Request)
	if err != nil {
		return err
	}
	prior, err := s.latestAttempt(ctx, job.ID)
	if err != nil {
		return err
	}
	switch decidePrior(prior, digest) {
	case priorRefuse:
		return ErrUnavailable
	case priorReuse:
		if recomputed, rerr := lane.decl.DigestRequestV1(prior.RequestBytes); rerr != nil || recomputed != prior.RequestSHA256 {
			return ErrUnavailable
		}
		if _, _, err := s.artifacts.Get(ctx, lane.artifact, prior.ArtifactSHA256); err == nil {
			report.AttemptID = prior.AttemptID
			return s.publish(ctx, job, payload.target(), prior.AttemptID, report, lane)
		}
		// Corrupt or missing artifact bytes: never bless them, never re-dispatch.
		fallthrough
	case priorReconcileFirst:
		// The prior attempt may have been billed. Record UNKNOWN through the
		// existing guarded resolution so the next claim reconciles the ORIGINAL
		// journaled identity; no paid call happens here.
		if err := s.store.Resolve(ctx, job, s.owner, jobs.Resolution{Kind: jobs.ResolutionUnknown, RetryAfter: s.retry}); err != nil {
			return err
		}
		report.Outcome = "unknown"
		if prior != nil {
			report.AttemptID = prior.AttemptID
		}
		return nil
	}
	// Fresh original dispatch.
	var identity paiddispatch.AttemptIdentityV1
	var result paidDispatch
	var transportErr error
	var artifactDigest string
	err = borrow(ctx, s.db, func(tx *sql.Tx) error {
		hold, err := s.store.LockLeaseTx(ctx, tx, job, s.owner)
		if err != nil {
			return err
		}
		at, err := dbClock(ctx, tx)
		if err != nil {
			return err
		}
		attempt, err := paiddispatch.AdmitDispatchTxV1(ctx, s.store, tx, job, s.owner, hold, at, lane.decl, payload.Request)
		if err != nil {
			return err
		}
		identity, err = attempt.IdentityV1()
		if err != nil {
			return err
		}
		// Durable journal BEFORE transport, on its own committed connection.
		if err := s.recordAttempt(ctx, identity, payload.Request); err != nil {
			return err
		}
		report.AttemptID = identity.AttemptID
		key, err := s.keySource(ctx)
		if err != nil {
			return errKeyUnavailable
		}
		result, transportErr = lane.dispatch(ctx, key, payload.Request)
		switch {
		case result.outcome.State == provider.NotDispatched:
			return errNotDispatched
		case result.outcome.State == provider.MayHaveActed:
			if err := s.markOutcome(ctx, identity.AttemptID, string(provider.MayHaveActed), result); err != nil {
				return err
			}
			settleAt, err := dbClock(ctx, tx)
			if err != nil {
				return err
			}
			if _, err := attempt.SettleUnknownTxV1(ctx, tx, settleAt, s.retry); err != nil {
				return err
			}
			return nil
		case transportErr != nil || !result.usable:
			// Complete response, unusable output: a KNOWN failure, not UNKNOWN.
			if err := s.markOutcome(ctx, identity.AttemptID, "rejected", result); err != nil {
				return err
			}
			return errRejected
		}
		// Usable output: durable artifact BEFORE the queue transaction commits.
		manifest := result.manifest
		manifest.CreatedAtUTC = time.Now().UTC().Format(time.RFC3339Nano)
		digest, err := s.artifacts.Put(ctx, lane.artifact, result.artifact, manifest)
		if err != nil {
			// The generation happened but its bytes are not durable: UNKNOWN.
			if err := s.markOutcome(ctx, identity.AttemptID, string(provider.ResponseReceived), result); err != nil {
				return err
			}
			settleAt, err := dbClock(ctx, tx)
			if err != nil {
				return err
			}
			if _, err := attempt.SettleUnknownTxV1(ctx, tx, settleAt, s.retry); err != nil {
				return err
			}
			return nil
		}
		artifactDigest = digest
		if err := s.markOutcome(ctx, identity.AttemptID, string(provider.ResponseReceived), result); err != nil {
			return err
		}
		if err := s.recordArtifact(ctx, identity.AttemptID, digest); err != nil {
			return err
		}
		// Terminal completion + fenced publication in THIS transaction. The
		// mandatory held completion inside publicationtx is the same guarded
		// success write the admission handle would issue; the handle is left
		// unconsumed so exactly one settlement occurs, atomic with publication.
		receipt, err := lane.publishInTx(ctx, tx, job, hold, payload.target(), artifactDigest)
		if err != nil {
			return err
		}
		report.Receipt = &receipt
		return nil
	})
	switch {
	case errors.Is(err, errKeyUnavailable), errors.Is(err, errNotDispatched):
		// No remote effect; the admission is lost with the rollback (disclosed
		// by the paiddispatch contract). Legacy generic safe retry.
		journalErr := s.markOutcome(ctx, identity.AttemptID, string(provider.NotDispatched), result)
		if rerr := s.store.Resolve(ctx, job, s.owner, jobs.Resolution{Kind: jobs.ResolutionRetrySafe, RetryAfter: s.retry}); rerr != nil {
			return errors.Join(rerr, journalErr)
		}
		report.Outcome = "not_dispatched"
		if errors.Is(err, errKeyUnavailable) {
			return errors.Join(errKeyUnavailable, journalErr)
		}
		return errors.Join(transportErr, journalErr)
	case errors.Is(err, errRejected):
		// Known unusable output: legacy generic terminal settlement, no retry.
		if rerr := s.store.Resolve(ctx, job, s.owner, jobs.Resolution{Kind: jobs.ResolutionTerminal}); rerr != nil {
			return rerr
		}
		report.Outcome = "rejected"
		return transportErr
	case err != nil:
		report.Receipt = nil
		return err
	}
	if report.Receipt != nil {
		// The commit succeeded: the publication fact is durable even if the
		// accounting journal write below fails; report it truthfully.
		report.Outcome = "published"
		if err := s.recordReceipt(ctx, identity.AttemptID, *report.Receipt, time.Now().UTC()); err != nil {
			return fmt.Errorf("published but receipt journaling failed: %w", err)
		}
		return nil
	}
	// UNKNOWN committed: journal the provisional settlement AFTER known COMMIT.
	report.Outcome = "unknown"
	if err := s.markSettlement(ctx, identity.AttemptID, string(paiddispatch.SettledUnknownV1)); err != nil {
		return fmt.Errorf("unknown committed but settlement journaling failed: %w", err)
	}
	return nil
}

// Internal control-flow sentinels; never returned to callers verbatim.
var (
	errKeyUnavailable = errors.New("provider key unavailable")
	errNotDispatched  = errors.New("attempt not dispatched")
	errRejected       = errors.New("provider output rejected")
)

// reconcilePaid composes settlement-only reconciliation under the ORIGINAL
// journaled attempt identity. It can never admit a fresh dispatch.
func (s *Service) reconcilePaid(ctx context.Context, job jobs.Job, report *Report, lane paidLane) error {
	var payload paidPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return ErrInvalid
	}
	digest, err := lane.decl.DigestRequestV1(payload.Request)
	if err != nil {
		return err
	}
	prior, err := s.latestAttempt(ctx, job.ID)
	if err != nil {
		return err
	}
	if prior == nil {
		// No journaled identity: no reconciliation admission is possible. Keep
		// the job UNKNOWN under the existing semantics; the reconciliation
		// budget eventually routes it to manual review. Never invent identity.
		if err := s.store.Resolve(ctx, job, s.owner, jobs.Resolution{Kind: jobs.ResolutionUnknown, RetryAfter: s.retry}); err != nil {
			return err
		}
		report.Outcome = "unknown"
		return nil
	}
	if prior.RequestSHA256 != digest {
		return ErrUnavailable
	}
	recomputed, err := lane.decl.DigestRequestV1(prior.RequestBytes)
	if err != nil || recomputed != prior.RequestSHA256 {
		// Internally inconsistent journal row: fail closed, never bind a
		// different request under the original attempt identity.
		return ErrUnavailable
	}
	report.AttemptID = prior.AttemptID
	// Crash recovery: a durable artifact journaled before the crash publishes
	// under the ORIGINAL identity without any new paid call.
	if prior.ArtifactSHA256 != "" {
		if _, _, err := s.artifacts.Get(ctx, lane.artifact, prior.ArtifactSHA256); err == nil {
			return s.publish(ctx, job, payload.target(), prior.AttemptID, report, lane)
		}
	}
	var noEffect bool
	err = borrow(ctx, s.db, func(tx *sql.Tx) error {
		hold, err := s.store.LockLeaseTx(ctx, tx, job, s.owner)
		if err != nil {
			return err
		}
		at, err := dbClock(ctx, tx)
		if err != nil {
			return err
		}
		attempt, err := paiddispatch.AdmitReconciliationTxV1(ctx, s.store, tx, job, s.owner, hold, at, lane.decl, prior.AttemptID, prior.RequestBytes)
		if err != nil {
			return err
		}
		// Free observation only; never a paid call. A key failure is unresolved.
		var probe ProbeReport
		if key, kerr := s.keySource(ctx); kerr == nil {
			probe, _ = s.probe.Probe(ctx, key, *prior)
		}
		if err := s.recordObservation(ctx, prior.AttemptID, probe); err != nil {
			return err
		}
		settleAt, err := dbClock(ctx, tx)
		if err != nil {
			return err
		}
		if probe.AttestedNoEffect && prior.ArtifactSHA256 == "" {
			noEffect = true
			_, err = attempt.SettleNoEffectTxV1(ctx, tx, settleAt, s.retry)
			return err
		}
		// A journaled artifact contradicts a no-effect attestation; stay UNKNOWN.
		_, err = attempt.SettleUnknownTxV1(ctx, tx, settleAt, s.retry)
		return err
	})
	if err != nil {
		return err
	}
	if noEffect {
		report.Outcome = "no_effect"
		if err := s.markSettlement(ctx, prior.AttemptID, string(paiddispatch.SettledNoEffectV1)); err != nil {
			return fmt.Errorf("no-effect committed but settlement journaling failed: %w", err)
		}
		return nil
	}
	report.Outcome = "unknown"
	if err := s.markSettlement(ctx, prior.AttemptID, string(paiddispatch.SettledUnknownV1)); err != nil {
		return fmt.Errorf("unknown committed but settlement journaling failed: %w", err)
	}
	return nil
}

// publish runs the completion+publication transaction for a verified durable
// artifact (original dispatch reuse or same-identity reconciliation).
func (s *Service) publish(ctx context.Context, job jobs.Job, target publicationtx.TargetV1, attemptID uuid.UUID, report *Report, lane paidLane) error {
	var receipt publicationtx.StageReadyReceiptV1
	err := borrow(ctx, s.db, func(tx *sql.Tx) error {
		hold, err := s.store.LockLeaseTx(ctx, tx, job, s.owner)
		if err != nil {
			return err
		}
		r, err := lane.publishInTx(ctx, tx, job, hold, target, "")
		if err != nil {
			return err
		}
		receipt = r
		return nil
	})
	if err != nil {
		return err
	}
	report.Receipt = &receipt
	report.Outcome = "published"
	if err := s.recordReceipt(ctx, attemptID, receipt, time.Now().UTC()); err != nil {
		return fmt.Errorf("published but receipt journaling failed: %w", err)
	}
	return nil
}

// publishContent performs the app-declared content write and the mandatory
// completion-first fenced publication in the SAME borrowed transaction. An
// empty digest means the artifact was already journaled (recovery reuse). The
// contentColumn is the lane's own app-owned column; the publication declaration
// names the lane's own publication column. extraGuard is the lane's additional
// fenced WHERE condition (audio requires the script already published).
func (s *Service) publishContent(ctx context.Context, tx *sql.Tx, job jobs.Job, hold *sqlstore.LeaseHold, target publicationtx.TargetV1, digest, contentColumn, extraGuard string, pubDecl *publicationtx.DeclarationV1) (publicationtx.StageReadyReceiptV1, error) {
	at, err := dbClock(ctx, tx)
	if err != nil {
		return publicationtx.StageReadyReceiptV1{}, err
	}
	if digest == "" {
		// Recovery: bind the journaled artifact digest under the same fence.
		if err := tx.QueryRowContext(ctx, `SELECT artifact_sha256 FROM public.app_paid_attempts WHERE job_id=$1 ORDER BY seq DESC LIMIT 1`, job.ID).Scan(&digest); err != nil {
			return publicationtx.StageReadyReceiptV1{}, err
		}
		if digest == "" {
			return publicationtx.StageReadyReceiptV1{}, ErrUnavailable
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE public.app_briefing_resources
	 SET `+contentColumn+`=$1, version=version+1, updated_at=clock_timestamp()
	 WHERE id=$2 AND workspace_id=$3 AND incarnation=$4 AND version=$5
	 AND tombstoned_at IS NULL`+extraGuard,
		digest, target.ID, target.Workspace, target.Incarnation, target.Version)
	if err != nil {
		return publicationtx.StageReadyReceiptV1{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return publicationtx.StageReadyReceiptV1{}, err
	}
	if n != 1 {
		return publicationtx.StageReadyReceiptV1{}, ErrUnavailable
	}
	target.Version++
	return publicationtx.CompleteHeldWithPublicationTxV1(ctx, s.store, tx, job, s.owner, hold, at, pubDecl, target, at.UTC())
}

// advancePlan composes the local checkpoint-family stage continuation up to the
// exact native seam. At AMOS 9975526e (#563 merged) the provisional
// ContinueStageTxV1 origin STILL refuses AdmitNextStageTxV1 with
// ErrNextStageUnsupported by design: the supported settled origin
// (ContinueSettledStageTxV1) requires a native admission handle minted by the
// internal continuation owner after sole-Worker settlement, and that handle
// type is repo-internal — external modules cannot mint it. This composition
// therefore keeps the whole borrowed transaction rolled back (continuation AND
// checkpoint) and reports the safe retry; it never fakes stage progress and
// never substitutes a generic settlement for the missing native admission.
func (s *Service) advancePlan(ctx context.Context, job jobs.Job, report *Report) error {
	var payload planPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return ErrInvalid
	}
	if payload.StageID != "plan" || payload.NextStageID != "narrate" {
		return ErrInvalid
	}
	var seamErr error
	err := borrow(ctx, s.db, func(tx *sql.Tx) error {
		hold, err := s.store.LockLeaseTx(ctx, tx, job, s.owner)
		if err != nil {
			return err
		}
		at, err := dbClock(ctx, tx)
		if err != nil {
			return err
		}
		stage, err := workresolve.ContinueStageTxV1(ctx, s.store, tx, job, s.owner, hold, at, s.plan.delay, s.plan.selection, job.FenceToken)
		if err != nil {
			return err
		}
		facts := stage.FactsV1()
		encoded, err := json.Marshal(struct {
			Submitted json.RawMessage               `json:"submitted"`
			Facts     queueconsumption.CompletionV1 `json:"facts"`
		}{Submitted: payload.Body, Facts: facts})
		if err != nil {
			return err
		}
		checkpointID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		// App-declared checkpoint write in the SAME borrowed transaction. It
		// shares the seam's rollback: no checkpoint survives a refused advance.
		if _, err := tx.ExecContext(ctx, `INSERT INTO public.app_stage_checkpoints
		 (id, job_id, fence_token, stage_id, body, sample_at) VALUES ($1,$2,$3,$4,$5,$6)`,
			checkpointID, job.ID, facts.FenceToken, payload.StageID, encoded, facts.SampleAt); err != nil {
			return err
		}
		seamErr = stage.AdmitNextStageTxV1(ctx, tx)
		if seamErr == nil {
			// The PROVISIONAL origin must never admit: a success here would
			// contradict the pinned AMOS contract and requires review, not
			// coasting. The supported settled origin is repo-internal.
			return ErrUnavailable
		}
		return seamErr
	})
	if errors.Is(err, workresolve.ErrNextStageUnsupported) {
		// Legacy generic safe retry: the queue keeps its original fence and
		// attempt budget; no stage progress is recorded anywhere.
		if rerr := s.store.Resolve(ctx, job, s.owner, jobs.Resolution{Kind: jobs.ResolutionRetrySafe, RetryAfter: s.retry}); rerr != nil {
			return rerr
		}
		report.Outcome = "stage_blocked"
		return ErrStageAdvanceBlocked
	}
	return err
}
