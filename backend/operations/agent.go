package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ajent-social/amos/app/operation"
	"github.com/ajent-social/amos/jobs"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

type AgentReceipt struct {
	Item, Work uuid.UUID
	At         time.Time
}

type agentRef struct {
	Workspace uuid.UUID `json:"workspace_id"`
	Item      uuid.UUID `json:"item_id"`
}

// AcceptAgentText runs only inside the AMOS-authorized invocation transaction.
// The source, publication target and work intent commit with its replay receipt.
// No credential, provider parameter or destination comes from the agent.
func (s *Service) AcceptAgentText(ctx context.Context, call operation.InvocationContext, title, text string) (AgentReceipt, error) {
	w, p := call.Selection.Workspace, call.Principal
	if s == nil || p.InstallationID() != s.install || p.ApplicationID() != s.app || p.PersonID() == uuid.Nil ||
		w.Kind != "personal" || w.State != "active" || w.PersonalOwnerID != p.PersonID() || call.Resource.ID != w.ID ||
		call.Resource.Type != "workspace" || call.Resource.WorkspaceID != w.ID || call.InvocationID == uuid.Nil || call.DB == nil || call.Effects == nil {
		return AgentReceipt{}, ErrInvalid
	}
	return s.enqueueAgent(ctx, call.DB, call.Effects, w.ID, title, text)
}

type agentDB interface {
	QueryRowContext(context.Context, string, ...any) operation.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *Service) enqueueAgent(ctx context.Context, db agentDB, effects operation.EffectEnqueuer, workspace uuid.UUID, title, text string) (AgentReceipt, error) {
	if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 4096 || utf8.RuneCountInString(title) > 160 {
		return AgentReceipt{}, ErrInvalid
	}
	if title == "" {
		title = "Agent briefing"
	}
	var now time.Time
	if err := db.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now); err != nil {
		return AgentReceipt{}, err
	}
	// Use the same reviewed catalog as the live briefing client. Reserve
	// conservatively for the UTF-8 input and framing; the ledger settles usage.
	req := ScriptRequest{Workspace: workspace, Title: title, Source: text,
		Model: "openai/gpt-4o-mini", MaxTokens: 400, PromptTokens: len(text) + 1024,
		Price:    provider.Price{PromptMicroUSDPerMillion: 150000, CompletionMicroUSDPerMillion: 600000},
		Deadline: now.Add(25 * time.Minute),
		Audio:    &AudioIntent{Model: "elevenlabs/eleven-turbo-v2", Voice: "9BWtsMINqrJLrRacOk9x", PromptTokens: 2000, MaxCompletionTokens: 8000, PromptPriceMicroUSDPerMillion: 30000000, CompletionPriceMicroUSDPerMillion: 30000000}}
	canonical, err := scriptBytes(ctx, req)
	if err != nil {
		return AgentReceipt{}, err
	}
	if _, err = s.plan.paidDecl.DigestRequestV1(canonical); err != nil {
		return AgentReceipt{}, ErrInvalid
	}
	id, err := uuid.NewV7()
	if err != nil {
		return AgentReceipt{}, err
	}
	inc, err := uuid.NewV7()
	if err != nil {
		return AgentReceipt{}, err
	}
	private, err := json.Marshal(paidPayload{ResourceID: id, WorkspaceID: workspace, Incarnation: inc, Version: 1, Request: canonical, Audio: req.Audio})
	if err != nil || len(private) > 65536 {
		return AgentReceipt{}, ErrInvalid
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO public.app_briefing_resources(id,workspace_id,incarnation,version,title) VALUES($1,$2,$3,1,$4)`, id, workspace, inc, title); err != nil {
		return AgentReceipt{}, err
	}
	ref, err := json.Marshal(agentRef{workspace, id})
	if err != nil {
		return AgentReceipt{}, err
	}
	job, err := effects.Enqueue(ctx, 0, jobs.Intent{Kind: KindScript, Payload: ref, Deadline: req.Deadline, ExternalEffect: true})
	if err != nil {
		return AgentReceipt{}, err
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO public.app_agent_sources(item_id,workspace_id,job_id,payload) VALUES($1,$2,$3,$4)`, id, workspace, job.ID, private); err != nil {
		return AgentReceipt{}, err
	}
	return AgentReceipt{id, job.ID, now.UTC()}, nil
}

// Only the worker reads the private source. The job holds two identifiers.
func (s *Service) resolveAgentPayload(ctx context.Context, job *jobs.Job) error {
	var ref agentRef
	if err := json.Unmarshal(job.Payload, &ref); err != nil {
		return err
	}
	if ref.Item == uuid.Nil {
		return nil
	}
	if ref.Workspace == uuid.Nil || !job.ExternalEffect || job.InstallationID != s.install || job.ApplicationID != s.app {
		return ErrInvalid
	}
	var private []byte
	var incarnation uuid.UUID
	if err := s.db.QueryRowContext(ctx, `SELECT s.payload,r.incarnation FROM public.app_agent_sources s
 JOIN public.app_briefing_resources r ON r.id=s.item_id AND r.workspace_id=s.workspace_id
 WHERE s.item_id=$1 AND s.workspace_id=$2 AND s.job_id=$3 AND r.tombstoned_at IS NULL`, ref.Item, ref.Workspace, job.ID).Scan(&private, &incarnation); err != nil {
		return err
	}
	var p paidPayload
	if json.Unmarshal(private, &p) != nil || p.ResourceID != ref.Item || p.WorkspaceID != ref.Workspace || p.Incarnation != incarnation || p.Version != 1 || p.Audio == nil || !p.Audio.valid() {
		return ErrInvalid
	}
	job.Payload = private
	return nil
}
