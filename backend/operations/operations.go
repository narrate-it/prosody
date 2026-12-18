// Package operations composes the Prosody application operations (submit ->
// generate -> listen) against the landed AMOS public B/C surface at exact
// revision 9975526e17cfe5ca53c18aa3710e9207f6357638 (app/queueconsumption #571,
// app/workresolve #575 + #563, app/paiddispatch #574, app/publicationtx #576).
//
// It is application-owned composition ONLY: no AMOS internal import, no private
// authority table, no second scheduler and no alternate settlement path. Every
// queue write goes through the public jobs/sqlstore repository inside a borrowed
// transaction the caller commits; every completion fact stays provisional until
// that known COMMIT and is never presented as native finality (F) or a durable
// AMOS receipt.
//
// Three job lanes are composed:
//
//   - prosody.briefing.script: one paid external-effect rewrite dispatch through
//     app/paiddispatch around the application-owned BYOK provider transport
//     (backend/provider budget ledger + durable artifact store), with an
//     app-owned durable settlement journal recorded BEFORE transport, one-use
//     UNKNOWN settlement, same-identity Reconcile admission, and terminal
//     completion + fenced publication through app/publicationtx in ONE borrowed
//     transaction. The published read path serves only rows whose declared
//     publication column is non-NULL.
//
//   - prosody.briefing.audio: the SAME paid single-stage composition around the
//     budgeted speech transport (mp3). Its intake binds the exact published
//     script bytes; its publication declares the app-owned audio_published_at
//     column and requires the script publication first. A script intake may
//     declare an audio intent; the sole worker then submits the audio job as a
//     fresh application intake AFTER the script publication's known COMMIT.
//     This is application-owned chaining of two single-stage paid jobs, NOT a
//     checkpoint-family stage advance and NOT a native next-stage admission.
//
//   - prosody.briefing.plan: the local checkpoint-family stage continuation
//     through app/queueconsumption + app/workresolve with an app-declared
//     same-transaction checkpoint write. At this pin AMOS #563 HAS landed the
//     native sole-Worker settlement and next-stage admission, but the supported
//     settled origin (ContinueSettledStageTxV1) carries a repo-internal admission
//     type external modules cannot mint; the provisional ContinueStageTxV1
//     origin still fail-closes AdmitNextStageTxV1 with ErrNextStageUnsupported
//     BY DESIGN. This lane therefore still refuses with ErrStageAdvanceBlocked,
//     rolls back the whole borrowed transaction and reports a safe retry; it
//     never fakes stage progress. The submit -> generate -> listen journey is
//     served by the two paid lanes above, which need no next-stage admission.
//
// The native published feed/media closure read side (internal/consumptionresources)
// is not importable; ReadPublished/ReadPublishedAudio are the application-owned
// reads against the same declared publication-column contract, not that native
// closure.
package operations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/ajent-social/amos/app/publicationtx"
	"github.com/ajent-social/amos/app/workresolve"
	"github.com/ajent-social/amos/jobs"
	"github.com/ajent-social/amos/jobs/sqlstore"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

var (
	// ErrInvalid reports a malformed declaration or argument, refused before
	// any SQL. It grants nothing and proves no outcome.
	ErrInvalid = errors.New("invalid operations declaration")
	// ErrUnavailable reports a refused or unavailable operation. Every error
	// after entry into a borrowed transaction requires caller rollback; neither
	// sentinel proves COMMIT.
	ErrUnavailable = errors.New("operation unavailable")
	// ErrUnpublished refuses a read of a missing, foreign, tombstoned or
	// unpublished resource without disclosing which case held, mirroring the
	// native read-side publication admission.
	ErrUnpublished = errors.New("briefing unpublished")
	// ErrStageAdvanceBlocked is the precise, visible refusal at the native
	// next-stage seam. AMOS #563 (merged at 9975526e) landed the native
	// sole-Worker settlement and next-stage admission, but the settled admission
	// handle is minted only inside AMOS: the public ContinueSettledStageTxV1
	// signature carries a repo-internal admission type external modules cannot
	// construct, and the provisional ContinueStageTxV1 origin still fail-closes
	// by design. It wraps workresolve.ErrNextStageUnsupported so errors.Is
	// matches both. It is not retryable into success from this module: a
	// supported checkpoint-family advance requires a public settled-admission
	// handoff and a reviewed revisit of this composition.
	ErrStageAdvanceBlocked = fmt.Errorf("prosody checkpoint stage advance blocked: settled next-stage admission is repo-internal in AMOS: %w", workresolve.ErrNextStageUnsupported)
)

// Job kinds owned by this composition.
const (
	KindScript = "prosody.briefing.script"
	KindAudio  = "prosody.briefing.audio"
	KindPlan   = "prosody.briefing.plan"
)

// Transport is the paid provider transport the dispatch admission wraps. The
// real binding is *provider.Provider (application-owned BYOK OpenRouter client
// bound to one cumulative budget ledger); there is no unbudgeted paid path.
// Tests may substitute a stub; a stub never qualifies the live provider.
type Transport interface {
	Rewrite(ctx context.Context, key string, r provider.RewriteRequest, a provider.Admission) (provider.RewriteResult, error)
}

// SpeechTransport is the paid speech transport the audio lane's dispatch
// admission wraps. The real binding is *provider.Provider (one budgeted
// /audio/speech call, mp3, conservative reserved charge); there is no
// unbudgeted paid path. Tests may substitute a stub; a stub never qualifies
// the live provider.
type SpeechTransport interface {
	Synthesize(ctx context.Context, key string, r provider.SpeechRequest, a provider.Admission) (provider.SpeechResult, error)
}

// ReconcileProbe reports the application's free remote observation for one
// journaled attempt during a Reconcile claim. It must never dispatch a paid
// call. AttestedNoEffect is an explicit application attestation that the remote
// attempt had no effect; AMOS does not verify provider truth, and absence of
// evidence is NOT no-effect proof. The default probe never attests no-effect.
type ReconcileProbe interface {
	Probe(ctx context.Context, key string, rec AttemptRecord) (ProbeReport, error)
}

// ProbeReport is the copied observation of one reconciliation probe. Cost is
// the provider's own metadata figure when readable; it is observation, not a
// settled invoice.
type ProbeReport struct {
	Cost             *provider.GenerationCost
	AttestedNoEffect bool
}

// Config binds the composition. Every field is required except Probe (a
// conservative never-attest default is installed) and RetryAfter (defaults to
// one second). The Service never discovers, logs or embeds the provider key;
// KeySource is the custody owner's per-call supply.
type Config struct {
	DB             *sql.DB
	Store          *sqlstore.Store
	Plan           *Plan
	Transport      Transport
	Speech         SpeechTransport
	KeySource      func(context.Context) (string, error)
	Artifacts      *provider.Store
	Probe          ReconcileProbe
	InstallationID uuid.UUID
	ApplicationID  uuid.UUID
	Owner          string
	Lease          time.Duration
	RetryAfter     time.Duration
}

// Service is the sole-worker application composition. It owns no background
// loop, timer or retry scheduler: RunOne claims and processes at most one job
// per call through the public repository, and the caller drives repetition.
type Service struct {
	db        *sql.DB
	store     *sqlstore.Store
	plan      *Plan
	transport Transport
	speech    SpeechTransport
	script    paidLane
	audio     paidLane
	keySource func(context.Context) (string, error)
	artifacts *provider.Store
	probe     ReconcileProbe
	install   uuid.UUID
	app       uuid.UUID
	owner     string
	lease     time.Duration
	retry     time.Duration
}

// New validates the configuration before any SQL. A nil dependency, malformed
// owner or non-positive lease refuses; nothing is discovered or defaulted
// silently except the documented Probe/RetryAfter defaults.
func New(cfg Config) (*Service, error) {
	if cfg.DB == nil || cfg.Store == nil || !cfg.Plan.valid() || cfg.Transport == nil || cfg.Speech == nil ||
		cfg.KeySource == nil || cfg.Artifacts == nil ||
		cfg.InstallationID == uuid.Nil || cfg.ApplicationID == uuid.Nil ||
		cfg.Owner == "" || len(cfg.Owner) > 128 || strings.TrimSpace(cfg.Owner) != cfg.Owner ||
		strings.IndexFunc(cfg.Owner, unicode.IsControl) >= 0 || cfg.Lease <= 0 || cfg.RetryAfter < 0 {
		return nil, ErrInvalid
	}
	probe := cfg.Probe
	if probe == nil {
		probe = conservativeProbe{}
	}
	retry := cfg.RetryAfter
	if retry == 0 {
		retry = time.Second
	}
	s := &Service{
		db: cfg.DB, store: cfg.Store, plan: cfg.Plan, transport: cfg.Transport, speech: cfg.Speech,
		keySource: cfg.KeySource, artifacts: cfg.Artifacts, probe: probe,
		install: cfg.InstallationID, app: cfg.ApplicationID,
		owner: cfg.Owner, lease: cfg.Lease, retry: retry,
	}
	s.script = paidLane{
		kind: KindScript, decl: cfg.Plan.paidDecl, artifact: provider.KindScript,
		decode: func(b []byte) error { _, err := decodePaidRequest(b); return err },
		dispatch: func(ctx context.Context, key string, canonical []byte) (paidDispatch, error) {
			req, err := decodePaidRequest(canonical)
			if err != nil {
				return paidDispatch{}, err
			}
			r, terr := s.transport.Rewrite(ctx, key, req.rewrite(), req.admission())
			return paidDispatch{
				outcome: r.Outcome, chargedMicroUSD: r.ChargedMicroUSD, chargeBasis: r.ChargeBasis,
				usable:   strings.TrimSpace(r.Text) != "",
				artifact: []byte(r.Text),
				manifest: provider.Manifest{
					Kind: provider.KindScript, Model: req.Model,
					GenerationID: r.Outcome.GenerationID, RequestID: r.Outcome.RequestID,
					PromptTokens: r.Outcome.PromptTokens, CompletionTokens: r.Outcome.CompletionTokens,
					CostMicroUSD: r.ChargedMicroUSD, CostBasis: string(r.ChargeBasis),
				},
			}, terr
		},
		publishInTx: func(ctx context.Context, tx *sql.Tx, job jobs.Job, hold *sqlstore.LeaseHold, target publicationtx.TargetV1, digest string) (publicationtx.StageReadyReceiptV1, error) {
			return s.publishContent(ctx, tx, job, hold, target, digest, "script_sha256", " AND published_at IS NULL", s.plan.pubDecl)
		},
	}
	s.audio = paidLane{
		kind: KindAudio, decl: cfg.Plan.audioDecl, artifact: provider.KindAudio,
		decode: func(b []byte) error { _, err := decodeAudioRequest(b); return err },
		dispatch: func(ctx context.Context, key string, canonical []byte) (paidDispatch, error) {
			req, err := decodeAudioRequest(canonical)
			if err != nil {
				return paidDispatch{}, err
			}
			r, terr := s.speech.Synthesize(ctx, key, req.speech(), req.admission())
			return paidDispatch{
				outcome: r.Outcome, chargedMicroUSD: r.ChargedMicroUSD, chargeBasis: r.ChargeBasis,
				// The lane requests response_format=mp3 and serves audio/mpeg;
				// a non-MPEG audio response is unusable, never served mislabeled.
				usable:   len(r.Audio) > 0 && strings.HasPrefix(r.ContentType, "audio/mpeg"),
				artifact: r.Audio,
				manifest: provider.Manifest{
					Kind: provider.KindAudio, Model: req.Model,
					GenerationID: r.Outcome.GenerationID, RequestID: r.Outcome.RequestID,
					PromptTokens: r.Outcome.PromptTokens, CompletionTokens: r.Outcome.CompletionTokens,
					CostMicroUSD: r.ChargedMicroUSD, CostBasis: string(r.ChargeBasis),
				},
			}, terr
		},
		publishInTx: func(ctx context.Context, tx *sql.Tx, job jobs.Job, hold *sqlstore.LeaseHold, target publicationtx.TargetV1, digest string) (publicationtx.StageReadyReceiptV1, error) {
			return s.publishContent(ctx, tx, job, hold, target, digest, "audio_sha256", " AND published_at IS NOT NULL AND audio_published_at IS NULL", s.plan.audioPubDecl)
		},
	}
	return s, nil
}

// conservativeProbe never attests no-effect and reads no metadata. An operator
// wanting the free generation-cost observation supplies NewGenerationCostProbe.
type conservativeProbe struct{}

func (conservativeProbe) Probe(context.Context, string, AttemptRecord) (ProbeReport, error) {
	return ProbeReport{}, nil
}

// generationCostProbe reads the provider's free generation-metadata endpoint
// for the journaled generation reference. It NEVER attests no-effect: a missing
// or failed metadata read is unresolved, not proof of absence.
type generationCostProbe struct {
	client *provider.Client
}

// NewGenerationCostProbe binds the free metadata read of one application-owned
// provider client. It makes no paid call.
func NewGenerationCostProbe(c *provider.Client) (ReconcileProbe, error) {
	if c == nil {
		return nil, ErrInvalid
	}
	return generationCostProbe{client: c}, nil
}

func (p generationCostProbe) Probe(ctx context.Context, key string, rec AttemptRecord) (ProbeReport, error) {
	if rec.GenerationID == "" {
		return ProbeReport{}, nil
	}
	cost, err := p.client.GenerationCost(ctx, key, rec.GenerationID)
	if err != nil {
		// Unresolved observation; never no-effect proof, never a paid retry.
		return ProbeReport{}, nil
	}
	return ProbeReport{Cost: &cost}, nil
}
