package agent

import (
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ajent-social/amos/app/operation"
	"github.com/ajent-social/amos/apphost"
	"github.com/ajent-social/amos/identity"
	"github.com/ajent-social/amos/migrations"
	"github.com/ajent-social/amos/policy"
	"github.com/ajent-social/amos/workspace/authorization"
	wc "github.com/ajent-social/amos/workspace/context"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/operations"
)

const OperationID = "prosody.messages.submit-text"
const EffectKind = operations.KindScript
const InputSchema = `{"type":"object","properties":{"idempotencyKey":{"type":"string","description":"Globally unique submission key; 1\u2013256 decoded UTF-8 bytes, retained exactly on retries","minLength":1,"maxLength":256},"text":{"type":"string","description":"Original source to condense into a briefing","minLength":1,"maxLength":4096},"title":{"type":"string","description":"Optional briefing title","minLength":1,"maxLength":160}},"required":["idempotencyKey","text"],"additionalProperties":false}`
const OutputSchema = `{"type":"object","properties":{"itemId":{"type":"string","description":"Durably accepted item","format":"uuid","minLength":36,"maxLength":36},"workId":{"type":"string","description":"Durable work receipt","format":"uuid","minLength":36,"maxLength":36},"status":{"type":"string","description":"Acceptance state","enum":["accepted"],"minLength":1,"maxLength":32},"acceptedAt":{"type":"string","description":"Original durable acceptance time, retained on replay","format":"date-time","minLength":20,"maxLength":35}},"required":["itemId","workId","status","acceptedAt"],"additionalProperties":false}`
const PayloadSchema = `{"type":"object","properties":{"workspace_id":{"type":"string","description":"Current workspace","format":"uuid","minLength":36,"maxLength":36},"item_id":{"type":"string","description":"Immutable source item","format":"uuid","minLength":36,"maxLength":36}},"required":["workspace_id","item_id"],"additionalProperties":false}`

type Input struct {
	Key   string `json:"idempotencyKey"`
	Text  string `json:"text"`
	Title string `json:"title,omitempty"`
}
type Output struct {
	ItemID     string    `json:"itemId"`
	WorkID     string    `json:"workId"`
	Status     string    `json:"status"`
	AcceptedAt time.Time `json:"acceptedAt"`
}

type Payload struct {
	WorkspaceID string `json:"workspace_id"`
	ItemID      string `json:"item_id"`
}
type codec struct{ *operation.JSONCodec[Input] }

func (c codec) DecodeCanonical(raw operation.RawInput) (Input, []byte, error) {
	if len(raw.Body) > 65536 || !utf8.Valid(raw.Body) {
		return Input{}, nil, operations.ErrInvalid
	}
	in, canonical, err := c.JSONCodec.DecodeCanonical(raw)
	if err != nil {
		return Input{}, nil, err
	}
	if len(in.Key) > 256 || strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Text) == "" ||
		utf8.RuneCountInString(in.Text) > 4096 || len(in.Title) > 512 || (in.Title != "" && strings.TrimSpace(in.Title) == "") {
		return Input{}, nil, operations.ErrInvalid
	}
	return in, canonical, nil
}

type resolver struct{}

func (resolver) Resolve(p identity.Principal, s wc.Selection, _ Input) (operation.ResolvedResources, error) {
	w := s.Workspace
	if w.ID == uuid.Nil || w.Kind != "personal" || w.State != "active" || w.PersonalOwnerID == uuid.Nil || w.PersonalOwnerID != p.PersonID() {
		return operation.ResolvedResources{}, operations.ErrInvalid
	}
	r := policy.Resource{Type: "workspace", ID: w.ID, WorkspaceID: w.ID}
	return operation.ResolvedResources{AuthorizationResource: r, LockSet: []policy.Resource{r}}, nil
}
func contracts(svc *operations.Service) (*operation.FrozenRegistry, []byte, []byte, []operation.EffectDefinition, error) {
	if svc == nil {
		return nil, nil, nil, nil, errors.New("operations unavailable")
	}
	input, err := operation.NewJSONSchema([]byte(InputSchema))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	output, err := operation.NewJSONSchema([]byte(OutputSchema))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	payload, err := operation.NewJSONSchema([]byte(PayloadSchema))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ic, err := operation.NewJSONCodec[Input](input)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	oc, err := operation.NewJSONCodec[Output](output)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	pc, err := operation.NewJSONCodec[Payload](payload)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	effect, err := operation.BindEffect(EffectKind, pc)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	metadata := operation.Metadata{OperationID: OperationID, Method: "POST", Path: "/prosody/v1/messages/submit-text", InputType: "ProsodyTextInput", OutputType: "ProsodyReceipt", Features: []string{"typed-json"}, Revision: "prosody.text.v1", InputSchemaDigest: input.SchemaDigest(), OutputSchemaDigest: output.SchemaDigest(), Requirements: policy.Requirements{Permissions: []string{"prosody.messages.submit"}, Entitlements: []string{}, Assurance: identity.AAL1, MCPExposure: policy.MCPEligible}, SideEffect: operation.SideEffectExternal, Idempotency: operation.IdempotencyRequired, IdempotencyField: "/idempotencyKey", SuccessKind: operation.ResultAccepted, OutputClass: operation.OutputReplaySafe, MaxReplayBytes: 1024, Effects: []operation.EffectMetadata{{Kind: EffectKind, SchemaDigest: payload.SchemaDigest(), MaxBytes: 256, Privacy: "internal", External: true, WorkspaceField: "/workspace_id", MaxDeadlineMillis: 1800000}}}
	handler := func(ctx context.Context, call operation.InvocationContext, in Input) (operation.Result[Output], error) {
		if call.DB == nil || call.Effects == nil {
			return operation.Result[Output]{}, errors.New("transactional operation participants unavailable")
		}
		out, err := svc.AcceptAgentText(ctx, call, in.Title, in.Text)
		if err != nil {
			return operation.Result[Output]{}, err
		}
		return operation.Result[Output]{Kind: operation.ResultAccepted, Value: Output{ItemID: out.Item.String(), WorkID: out.Work.String(), Status: "accepted", AcceptedAt: out.At}}, nil
	}
	definition, err := operation.Bind(metadata, codec{ic}, resolver{}, oc, handler)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	registry, err := operation.NewRegistry(definition)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	digest := definition.DescriptorDigest()
	policyJSON := map[string]any{"operationId": OperationID, "permissions": metadata.Requirements.Permissions, "entitlements": []string{}, "assurance": "aal1", "mcp": "eligible", "sideEffect": "external", "idempotency": "required"}
	api, err := json.Marshal(map[string]any{"openapi": "3.1.1", "info": map[string]any{"title": "Prosody", "version": "1"}, "paths": map[string]any{metadata.Path: map[string]any{"post": map[string]any{"operationId": OperationID, "x-amos-policy": policyJSON, "requestBody": map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": json.RawMessage(InputSchema)}}}, "responses": map[string]any{"202": map[string]any{"description": "Durable source and work accepted", "content": map[string]any{"application/json": map[string]any{"schema": json.RawMessage(OutputSchema)}}}}}}}})
	if err != nil {
		return nil, nil, nil, nil, err
	}
	mapping, err := json.Marshal(map[string]any{"contract": "amos-mcp-bound-mapping-v1", "operations": []any{map[string]any{"operationId": OperationID, "toolName": "prosody_submit_text", "description": "Send a spoken briefing to the consenting user’s personal Prosody inbox. Reuse the same idempotencyKey and content when retrying. Acceptance is not delivery.", "descriptorDigest": hex.EncodeToString(digest[:]), "inputSchema": json.RawMessage(InputSchema), "outputSchema": json.RawMessage(OutputSchema), "workspaceSelection": "active_principal", "resourceSelection": "none"}}})
	return registry, api, mapping, []operation.EffectDefinition{effect}, err
}

//go:embed schema.sql
var schema string

func Migration() migrations.Migration {
	return migrations.Migration{Sequence: 22, Namespace: "application", Name: "prosody_agent", SQL: schema}
}

func Config(svc *operations.Service) (*apphost.ProductionMCPConfig, error) {
	registry, api, mapping, effects, err := contracts(svc)
	if err != nil {
		return nil, err
	}
	return &apphost.ProductionMCPConfig{Registry: registry, OpenAPI: api, Mapping: mapping, EnableCIMD: true, Permissions: []authorization.AppPermission{{Name: "prosody.messages.submit", Roles: []string{"owner"}}}, EffectDefinitions: effects, FirstMigration: 20, ApplicationMigrations: []migrations.Migration{Migration()}, Tables: map[string][3]string{
		"app_briefing_resources": {"", "id,workspace_id,incarnation,version,title", ""},
		"app_agent_sources":      {"", "item_id,workspace_id,job_id,payload", ""},
	}}, nil
}
