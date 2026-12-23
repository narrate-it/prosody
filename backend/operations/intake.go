package operations

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ajent-social/amos/app/publicationtx"
	"github.com/ajent-social/amos/jobs"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

// maxCanonicalRequestBytes bounds the canonical paid request before the resource
// insert. Base64 wrapping expands 4/3, so this keeps the queued payload under the
// 1MiB jobs store hard max with headroom for the JSON envelope.
const maxCanonicalRequestBytes = 700000

// hasBadControl reports disallowed control characters in intake text. Newline,
// tab and carriage return are permitted (they JSON-escape 2x); other control
// characters escape 6x and are refused so intake cannot admit work that balloons
// past the payload bound after the resource row is inserted.
func hasBadControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r'
	}) >= 0
}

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

// paidPayload is the bounded queued intake payload shared by both paid lanes.
// Request carries the exact canonical bytes base64-encoded: the queue stores
// payloads as jsonb, which re-formats raw JSON whitespace, so only a string
// encoding survives the queue losslessly and keeps the admission digest
// byte-stable. Audio is the optional follow-up audio intent declared at script
// intake; it sits OUTSIDE the canonical request bytes, so the script admission
// digest is unchanged by chaining.
type paidPayload struct {
	ResourceID  uuid.UUID    `json:"resource_id"`
	WorkspaceID uuid.UUID    `json:"workspace_id"`
	Incarnation uuid.UUID    `json:"incarnation"`
	Version     int64        `json:"version"`
	Request     []byte       `json:"request"`
	Audio       *AudioIntent `json:"audio,omitempty"`
}

func (p paidPayload) target() publicationtx.TargetV1 {
	return publicationtx.TargetV1{ID: p.ResourceID, Workspace: p.WorkspaceID, Incarnation: p.Incarnation, Version: p.Version}
}

// AudioIntent declares the follow-up audio synthesis at script intake. The
// spoken text is NOT caller-supplied: the audio intake binds the exact verified
// published script bytes. Prices are explicit current catalog figures; there
// is no guessed price and no default budget.
type AudioIntent struct {
	Model                             string `json:"model"`
	Voice                             string `json:"voice"`
	PromptTokens                      int    `json:"prompt_tokens"`
	MaxCompletionTokens               int    `json:"max_completion_tokens"`
	PromptPriceMicroUSDPerMillion     int64  `json:"prompt_price_micro_usd_per_million"`
	CompletionPriceMicroUSDPerMillion int64  `json:"completion_price_micro_usd_per_million"`
}

func (a AudioIntent) valid() bool {
	return a.Model != "" && utf8.ValidString(a.Model) && a.Voice != "" && utf8.ValidString(a.Voice) &&
		a.PromptTokens >= 1 && a.PromptTokens <= provider.MaxAdmissionTokens &&
		a.MaxCompletionTokens >= 1 && a.MaxCompletionTokens <= provider.MaxAdmissionTokens &&
		a.PromptPriceMicroUSDPerMillion >= 0 && a.PromptPriceMicroUSDPerMillion <= provider.MaxPriceMicroUSD &&
		a.CompletionPriceMicroUSDPerMillion >= 0 && a.CompletionPriceMicroUSDPerMillion <= provider.MaxPriceMicroUSD
}

// audioRequest is the canonical audio paid-dispatch request body. Its
// deterministic JSON encoding is the exact byte string hashed by
// DigestRequestV1 at admission and re-hashed from the durable journal at
// reconciliation. Text is the exact published script the intake verified.
type audioRequest struct {
	Model                             string `json:"model"`
	Voice                             string `json:"voice"`
	Text                              string `json:"text"`
	PromptTokens                      int    `json:"prompt_tokens"`
	MaxCompletionTokens               int    `json:"max_completion_tokens"`
	PromptPriceMicroUSDPerMillion     int64  `json:"prompt_price_micro_usd_per_million"`
	CompletionPriceMicroUSDPerMillion int64  `json:"completion_price_micro_usd_per_million"`
}

func (r audioRequest) speech() provider.SpeechRequest {
	return provider.SpeechRequest{Model: r.Model, Voice: r.Voice, Text: r.Text}
}

func (r audioRequest) admission() provider.Admission {
	return provider.Admission{
		PromptTokens:        r.PromptTokens,
		MaxCompletionTokens: r.MaxCompletionTokens,
		Price: provider.Price{
			PromptMicroUSDPerMillion:     r.PromptPriceMicroUSDPerMillion,
			CompletionMicroUSDPerMillion: r.CompletionPriceMicroUSDPerMillion,
		},
	}
}

func decodeAudioRequest(b []byte) (audioRequest, error) {
	var r audioRequest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return audioRequest{}, ErrInvalid
	}
	if dec.More() {
		return audioRequest{}, ErrInvalid
	}
	return r, nil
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
	// Audio optionally declares the follow-up synthesis. The sole worker
	// submits it as a fresh audio intake only AFTER the script publication's
	// known COMMIT; the same Deadline bounds both dispatches.
	Audio *AudioIntent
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

func scriptBytes(ctx context.Context, req ScriptRequest) ([]byte, error) {
	if ctx == nil || req.Workspace == uuid.Nil || req.Title == "" || len(req.Title) > 512 || !utf8.ValidString(req.Title) ||
		req.Model == "" || req.Source == "" || !utf8.ValidString(req.Model) || !utf8.ValidString(req.Source) || !utf8.ValidString(req.Instructions) ||
		len(req.Source) > provider.MaxSourceBytes || len(req.Instructions) > provider.MaxInstructionsBytes ||
		hasBadControl(req.Title) || hasBadControl(req.Source) || hasBadControl(req.Instructions) ||
		req.MaxTokens < 1 || req.MaxTokens > provider.MaxRewriteCompletionTokens ||
		req.PromptTokens < 1 || req.PromptTokens > provider.MaxAdmissionTokens ||
		req.Price.PromptMicroUSDPerMillion < 0 || req.Price.PromptMicroUSDPerMillion > provider.MaxPriceMicroUSD ||
		req.Price.CompletionMicroUSDPerMillion < 0 || req.Price.CompletionMicroUSDPerMillion > provider.MaxPriceMicroUSD ||
		req.Deadline.IsZero() || (req.Audio != nil && !req.Audio.valid()) {
		return nil, ErrInvalid
	}
	canonical, err := json.Marshal(paidRequest{
		Model: req.Model, Instructions: req.Instructions, Source: req.Source,
		MaxTokens: req.MaxTokens, PromptTokens: req.PromptTokens,
		PromptPriceMicroUSDPerMillion:     req.Price.PromptMicroUSDPerMillion,
		CompletionPriceMicroUSDPerMillion: req.Price.CompletionMicroUSDPerMillion,
	})
	if err != nil {
		return nil, ErrInvalid
	}
	// Refuse before any resource insert if the canonical request (base64-wrapped
	// into the queued payload, 4/3 expansion) could exceed the 1MiB store hard
	// max. Control characters are already rejected (they JSON-escape 6x); this
	// cap is the final guard against residual expansion orphaning a row.
	if len(canonical) > maxCanonicalRequestBytes {
		return nil, ErrInvalid
	}
	return canonical, nil
}

// SubmitScript validates the intake, creates the unpublished resource row and
// enqueues one external-effect script job. A failure after the resource insert
// leaves an orphaned UNPUBLISHED row, which the read path refuses exactly like
// a missing resource; nothing publishable is leaked by a refused intake.
func (s *Service) SubmitScript(ctx context.Context, req ScriptRequest) (Submission, error) {
	canonical, err := scriptBytes(ctx, req)
	if err != nil {
		return Submission{}, err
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
	payload, err := json.Marshal(paidPayload{
		ResourceID: target.ID, WorkspaceID: target.Workspace, Incarnation: target.Incarnation,
		Version: target.Version, Request: canonical, Audio: req.Audio,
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

// AudioRequest is one submit intake for the paid audio stage. The spoken text
// is the exact verified published script of the named resource; the caller
// supplies only the synthesis model/voice, the conservative budget admission
// and the dispatch deadline. Prices are explicit current catalog figures in
// integer micro-USD per million tokens; speech reports no token usage, so the
// full reservation is always charged conservatively.
type AudioRequest struct {
	Workspace           uuid.UUID
	ResourceID          uuid.UUID
	Model               string
	Voice               string
	PromptTokens        int
	MaxCompletionTokens int
	Price               provider.Price
	Deadline            time.Time
	IdempotencyKey      string
}

// SubmitAudio validates the intake against the CURRENT published script row
// and enqueues one external-effect audio job fenced at the observed version.
// It refuses unless the script publication is already visible (known COMMIT),
// the row is tombstone-free, no audio publication exists yet, and no prior audio
// job for the resource is still pending (queued/leased/unknown). The canonical
// request binds the exact verified script bytes, so a later script mutation
// cannot silently change what was dispatched under the journaled identity.
//
// The default idempotency key is FRESH per intake attempt: a stable per-resource
// key would either conflict on the deadline-bearing request hash or return a
// prior DEAD job forever, blocking retry after a terminal failure. The row lock
// plus the pending-job guard (one borrowed transaction) serializes concurrent
// intakes so a fresh key cannot race a still-pending attempt into a second paid
// dispatch; a terminal (dead) prior attempt leaves no pending job, so retry is
// admitted under a new original identity. A caller-supplied IdempotencyKey still
// deduplicates an identical retry through the repository's request-hash check.
func (s *Service) SubmitAudio(ctx context.Context, req AudioRequest) (Submission, error) {
	if ctx == nil || req.Workspace == uuid.Nil || req.ResourceID == uuid.Nil ||
		req.Model == "" || !utf8.ValidString(req.Model) || req.Voice == "" || !utf8.ValidString(req.Voice) ||
		req.PromptTokens < 1 || req.PromptTokens > provider.MaxAdmissionTokens ||
		req.MaxCompletionTokens < 1 || req.MaxCompletionTokens > provider.MaxAdmissionTokens ||
		req.Price.PromptMicroUSDPerMillion < 0 || req.Price.PromptMicroUSDPerMillion > provider.MaxPriceMicroUSD ||
		req.Price.CompletionMicroUSDPerMillion < 0 || req.Price.CompletionMicroUSDPerMillion > provider.MaxPriceMicroUSD ||
		req.Deadline.IsZero() {
		return Submission{}, ErrInvalid
	}
	var out Submission
	err := borrow(ctx, s.db, func(tx *sql.Tx) error {
		var target publicationtx.TargetV1
		var tombstone, published, audioPublished sql.NullTime
		var script sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT incarnation, version, tombstoned_at, published_at, audio_published_at, script_sha256
		 FROM public.app_briefing_resources WHERE id=$1 AND workspace_id=$2 FOR UPDATE`, req.ResourceID, req.Workspace).
			Scan(&target.Incarnation, &target.Version, &tombstone, &published, &audioPublished, &script)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnpublished
		}
		if err != nil {
			return err
		}
		if tombstone.Valid || !published.Valid || !finiteMicro(published.Time) || !script.Valid || script.String == "" {
			return ErrUnpublished
		}
		if audioPublished.Valid {
			return ErrUnavailable
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM public.amos_jobs
		 WHERE kind=$1 AND installation_id=$2 AND application_id=$3
		 AND payload->>'resource_id'=$4 AND status IN ('queued','leased','unknown')`,
			KindAudio, s.install, s.app, req.ResourceID.String()).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return ErrUnavailable
		}
		data, _, err := s.artifacts.Get(ctx, provider.KindScript, script.String)
		if err != nil {
			return ErrUnpublished
		}
		if len(data) > provider.MaxSpeechTextBytes {
			return ErrInvalid
		}
		target.ID, target.Workspace = req.ResourceID, req.Workspace
		price := req.Price
		canonical, err := json.Marshal(audioRequest{
			Model: req.Model, Voice: req.Voice, Text: string(data),
			PromptTokens: req.PromptTokens, MaxCompletionTokens: req.MaxCompletionTokens,
			PromptPriceMicroUSDPerMillion:     price.PromptMicroUSDPerMillion,
			CompletionPriceMicroUSDPerMillion: price.CompletionMicroUSDPerMillion,
		})
		if err != nil {
			return ErrInvalid
		}
		digest, err := s.plan.audioDecl.DigestRequestV1(canonical)
		if err != nil {
			return ErrInvalid
		}
		payload, err := json.Marshal(paidPayload{
			ResourceID: target.ID, WorkspaceID: target.Workspace, Incarnation: target.Incarnation,
			Version: target.Version, Request: canonical,
		})
		if err != nil {
			return ErrInvalid
		}
		key := req.IdempotencyKey
		if key == "" {
			fresh, err := uuid.NewV7()
			if err != nil {
				return ErrUnavailable
			}
			key = fresh.String()
		}
		job, err := s.store.EnqueueTx(ctx, tx, jobs.Intent{
			InstallationID: s.install, ApplicationID: s.app, Key: key, Kind: KindAudio,
			Payload: payload, ExternalEffect: true, Deadline: req.Deadline,
		})
		if err != nil {
			return err
		}
		out = Submission{Job: job, Resource: target, RequestBytes: canonical, RequestSHA: digest}
		return nil
	})
	if err != nil {
		return Submission{}, err
	}
	return out, nil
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
