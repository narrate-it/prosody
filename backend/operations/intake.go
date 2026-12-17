package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/ajent-social/amos/app/publicationtx"
	"github.com/ajent-social/amos/jobs"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

// paidRequest is the canonical paid-dispatch request body. Its deterministic
// JSON encoding is the exact byte string hashed by DigestRequestV1 at admission
// and re-hashed from the durable journal at reconciliation.
type paidRequest struct {
	Model                             string `json:"model"`
	Instructions                      string `json:"instructions"`
	Source                            string `json:"source"`
	MaxTokens                         int    `json:"max_tokens"`
	PromptTokens                      int    `json:"prompt_tokens"`
	PromptPriceMicroUSDPerMillion     int64  `json:"prompt_price_micro_usd_per_million"`
	CompletionPriceMicroUSDPerMillion int64  `json:"completion_price_micro_usd_per_million"`
}

func (r paidRequest) rewrite() provider.RewriteRequest {
	return provider.RewriteRequest{Model: r.Model, Instructions: r.Instructions, Source: r.Source, MaxTokens: r.MaxTokens}
}

func (r paidRequest) admission() provider.Admission {
	return provider.Admission{
		PromptTokens:        r.PromptTokens,
		MaxCompletionTokens: r.MaxTokens,
		Price: provider.Price{
			PromptMicroUSDPerMillion:     r.PromptPriceMicroUSDPerMillion,
			CompletionMicroUSDPerMillion: r.CompletionPriceMicroUSDPerMillion,
		},
	}
}

func decodePaidRequest(b []byte) (paidRequest, error) {
	var r paidRequest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return paidRequest{}, ErrInvalid
	}
	if dec.More() {
		return paidRequest{}, ErrInvalid
	}
	return r, nil
}

// scriptPayload is the bounded queued intake payload. Request carries the exact
// canonical bytes base64-encoded: the queue stores payloads as jsonb, which
// re-formats raw JSON whitespace, so only a string encoding survives the queue
// losslessly and keeps the admission digest byte-stable.
type scriptPayload struct {
	ResourceID  uuid.UUID `json:"resource_id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	Incarnation uuid.UUID `json:"incarnation"`
	Version     int64     `json:"version"`
	Request     []byte    `json:"request"`
}

func (p scriptPayload) target() publicationtx.TargetV1 {
	return publicationtx.TargetV1{ID: p.ResourceID, Workspace: p.WorkspaceID, Incarnation: p.Incarnation, Version: p.Version}
}

// planPayload is the local checkpoint-family intake payload.
type planPayload struct {
	StageID     string          `json:"stage_id"`
	NextStageID string          `json:"next_stage_id"`
	Body        json.RawMessage `json:"body"`
}

// ScriptRequest is one submit intake for the paid script stage. Prices are the
// explicit current catalog figures in integer micro-USD per million tokens;
// PromptTokens is the caller's conservative upper bound of the framed prompt.
// There is no guessed price and no default budget.
type ScriptRequest struct {
	Workspace      uuid.UUID
	Title          string
	Model          string
	Instructions   string
	Source         string
	MaxTokens      int
	PromptTokens   int
	Price          provider.Price
	Deadline       time.Time
	IdempotencyKey string
}

// Submission is the intake receipt: the enqueued job and the declared
// unpublished resource identity. It is provisional persistence until the
// enqueue's own commit; it grants no dispatch, budget or publication authority.
type Submission struct {
	Job          jobs.Job
	Resource     publicationtx.TargetV1
	RequestBytes []byte
	RequestSHA   [32]byte
}

// SubmitScript validates the intake, creates the unpublished resource row and
// enqueues one external-effect script job. A failure after the resource insert
// leaves an orphaned UNPUBLISHED row, which the read path refuses exactly like
// a missing resource; nothing publishable is leaked by a refused intake.
func (s *Service) SubmitScript(ctx context.Context, req ScriptRequest) (Submission, error) {
	if ctx == nil || req.Workspace == uuid.Nil || req.Title == "" || len(req.Title) > 512 || !utf8.ValidString(req.Title) ||
		req.Model == "" || req.Source == "" || !utf8.ValidString(req.Model) || !utf8.ValidString(req.Source) || !utf8.ValidString(req.Instructions) ||
		req.MaxTokens < 1 || req.MaxTokens > provider.MaxRewriteCompletionTokens || req.PromptTokens < 1 ||
		req.Price.PromptMicroUSDPerMillion < 0 || req.Price.CompletionMicroUSDPerMillion < 0 || req.Deadline.IsZero() {
		return Submission{}, ErrInvalid
	}
	canonical, err := json.Marshal(paidRequest{
		Model: req.Model, Instructions: req.Instructions, Source: req.Source,
		MaxTokens: req.MaxTokens, PromptTokens: req.PromptTokens,
		PromptPriceMicroUSDPerMillion:     req.Price.PromptMicroUSDPerMillion,
		CompletionPriceMicroUSDPerMillion: req.Price.CompletionMicroUSDPerMillion,
	})
	if err != nil {
		return Submission{}, ErrInvalid
	}
	digest, err := s.plan.paidDecl.DigestRequestV1(canonical)
	if err != nil {
		return Submission{}, ErrInvalid
	}
	resourceID, err := uuid.NewV7()
	if err != nil {
		return Submission{}, ErrUnavailable
	}
	incarnation, err := uuid.NewV7()
	if err != nil {
		return Submission{}, ErrUnavailable
	}
	target := publicationtx.TargetV1{ID: resourceID, Workspace: req.Workspace, Incarnation: incarnation, Version: 1}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO public.app_briefing_resources
	 (id, workspace_id, incarnation, version, title) VALUES ($1,$2,$3,$4,$5)`,
		target.ID, target.Workspace, target.Incarnation, target.Version, req.Title); err != nil {
		return Submission{}, err
	}
	payload, err := json.Marshal(scriptPayload{
		ResourceID: target.ID, WorkspaceID: target.Workspace, Incarnation: target.Incarnation,
		Version: target.Version, Request: canonical,
	})
	if err != nil {
		return Submission{}, ErrInvalid
	}
	key := req.IdempotencyKey
	if key == "" {
		key = target.ID.String()
	}
	job, err := s.store.Enqueue(ctx, jobs.Intent{
		InstallationID: s.install, ApplicationID: s.app, Key: key, Kind: KindScript,
		Payload: payload, ExternalEffect: true, Deadline: req.Deadline,
	})
	if err != nil {
		return Submission{}, err
	}
	return Submission{Job: job, Resource: target, RequestBytes: canonical, RequestSHA: digest}, nil
}

// PlanRequest is one submit intake for the local checkpoint-family plan stage.
// Body is the application-declared stage-zero checkpoint JSON object.
type PlanRequest struct {
	Workspace      uuid.UUID
	Body           json.RawMessage
	Deadline       time.Time
	IdempotencyKey string
}

// SubmitPlan enqueues the plan-stage job whose continuation toward "narrate"
// composes against the fail-closed next-stage seam. Advancement WILL refuse
// with ErrStageAdvanceBlocked until AMOS #563 lands; submitting the plan makes
// that dependency visible, it does not bypass it.
func (s *Service) SubmitPlan(ctx context.Context, req PlanRequest) (Submission, error) {
	if ctx == nil || req.Workspace == uuid.Nil || !json.Valid(req.Body) || len(req.Body) == 0 ||
		req.Body[0] != '{' || req.Deadline.IsZero() {
		return Submission{}, ErrInvalid
	}
	payload, err := json.Marshal(planPayload{StageID: "plan", NextStageID: "narrate", Body: req.Body})
	if err != nil {
		return Submission{}, ErrInvalid
	}
	key := req.IdempotencyKey
	if key == "" {
		key = uuid.NewString()
	}
	job, err := s.store.Enqueue(ctx, jobs.Intent{
		InstallationID: s.install, ApplicationID: s.app, Key: key, Kind: KindPlan,
		Payload: payload, ExternalEffect: false, Deadline: req.Deadline,
	})
	if err != nil {
		return Submission{}, err
	}
	return Submission{Job: job}, nil
}
