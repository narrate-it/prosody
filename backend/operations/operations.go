// Package operations composes the Prosody application operations (submit ->
// generate -> listen groundwork) against the landed AMOS public B/C surface at
// exact revision 9a44fad1d132e2527317946e4dfe4aa295e121d0 (app/queueconsumption
// #571, app/workresolve #575, app/paiddispatch #574, app/publicationtx #576).
//
// It is application-owned composition ONLY: no AMOS internal import, no private
// authority table, no second scheduler and no alternate settlement path. Every
// queue write goes through the public jobs/sqlstore repository inside a borrowed
// transaction the caller commits; every completion fact stays provisional until
// that known COMMIT and is never presented as native finality (F) or a durable
// AMOS receipt.
//
// Two job lanes are composed:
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
//   - prosody.briefing.plan: the local checkpoint-family stage continuation
//     through app/queueconsumption + app/workresolve with an app-declared
//     same-transaction checkpoint write. Second-stage advancement ALWAYS refuses
//     at AdmitNextStageTxV1 with ErrStageAdvanceBlocked (wrapping
//     workresolve.ErrNextStageUnsupported): the native queue-COMMIT owner and
//     next-stage journal admission are the OPEN AMOS draft #563. The composition
//     rolls back the whole borrowed transaction and reports a safe retry; it
//     never fakes stage progress.
//
// The full submit -> generate -> listen journey (script -> narrate -> published
// audio) is NOT possible until #563 lands; this package does not claim it. The
// native published feed/media closure read side (internal/consumptionresources)
// is not importable; ReadPublished is the application-owned read against the
// same declared publication-column contract, not that native closure.
package operations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/ajent-social/amos/app/workresolve"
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
	// ErrStageAdvanceBlocked is the precise, visible dependency refusal at the
	// missing native seam: AMOS OPEN draft #563 (native queue-COMMIT
	// marker/finality/recovery owner + next-stage journal admission). It wraps
	// workresolve.ErrNextStageUnsupported so errors.Is matches both. It is not
	// retryable into success: repeating the attempt cannot advance a stage
	// until that native owner lands and this composition is reviewed again.
	ErrStageAdvanceBlocked = fmt.Errorf("prosody stage advance blocked pending AMOS #563: %w", workresolve.ErrNextStageUnsupported)
)

// Job kinds owned by this composition.
const (
	KindScript = "prosody.briefing.script"
	KindPlan   = "prosody.briefing.plan"
)

// Transport is the paid provider transport the dispatch admission wraps. The
// real binding is *provider.Provider (application-owned BYOK OpenRouter client
// bound to one cumulative budget ledger); there is no unbudgeted paid path.
// Tests may substitute a stub; a stub never qualifies the live provider.
type Transport interface {
	Rewrite(ctx context.Context, key string, r provider.RewriteRequest, a provider.Admission) (provider.RewriteResult, error)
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
	if cfg.DB == nil || cfg.Store == nil || !cfg.Plan.valid() || cfg.Transport == nil ||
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
	return &Service{
		db: cfg.DB, store: cfg.Store, plan: cfg.Plan, transport: cfg.Transport,
		keySource: cfg.KeySource, artifacts: cfg.Artifacts, probe: probe,
		install: cfg.InstallationID, app: cfg.ApplicationID,
		owner: cfg.Owner, lease: cfg.Lease, retry: retry,
	}, nil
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
