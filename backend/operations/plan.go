package operations

import (
	"time"

	"github.com/ajent-social/amos/app/paiddispatch"
	"github.com/ajent-social/amos/app/publicationtx"
	"github.com/ajent-social/amos/app/queueconsumption"
	"github.com/ajent-social/amos/app/work"
)

// ResourceTable is the consumer-owned publication-bearing table. Its owning
// columns replicate the native read-side contract (UUID id/workspace/
// incarnation, INT8 version, nullable TIMESTAMPTZ tombstone and publication).
// It is declared by this module, installed by ApplySchema, and grants no AMOS
// authority.
const ResourceTable = "public.app_briefing_resources"

// PlanSpec names the exact role principals and continuation delay for the
// frozen declarations. Role names are comparison metadata for the seven-table
// family admission; installing roles/grants remains operator-owned.
type PlanSpec struct {
	NativeRole        string
	AppRole           string
	ContinuationDelay time.Duration
}

// Plan freezes every declaration the composition compares against: the
// local checkpoint-family continuation selection (stage "plan" -> "narrate"),
// the paid script-stage dispatch declaration, and the fenced publication
// declaration. All are immutable comparison metadata, never current authority.
type Plan struct {
	self         *Plan
	checkpoint   *work.Registration
	selection    *queueconsumption.SelectionV1
	paid         *work.Registration
	paidDecl     *paiddispatch.DeclarationV1
	pubDecl      *publicationtx.DeclarationV1
	audio        *work.Registration
	audioDecl    *paiddispatch.DeclarationV1
	audioPubDecl *publicationtx.DeclarationV1
	delay        time.Duration
}

// NewPlan freezes the declarations through the public AMOS packages only. It
// performs no SQL. The checkpoint registration is local-only (zero external
// effects) as the seven-table selection requires; the paid script stage is a
// separate plain registration whose single stage is the external effect.
func NewPlan(spec PlanSpec) (*Plan, error) {
	if spec.ContinuationDelay <= 0 || spec.ContinuationDelay%time.Microsecond != 0 {
		return nil, ErrInvalid
	}
	checkpoint, err := work.NewCheckpointRegistrationV2(
		work.Definition{
			ID: "prosody.briefing.plan", Revision: "v1", PayloadCodec: "job-v1", MaximumAge: time.Hour,
			Stages: []work.Stage{
				{ID: "plan", Profile: "amos-local-json-checkpoint-v1", RequestCodec: "request-v1", ResultCodec: "amos-checkpoint-bundle-v1", MaximumResultBytes: 64 << 10},
				{ID: "narrate", Profile: "amos-local-json-checkpoint-v1", RequestCodec: "request-v1", ResultCodec: "amos-checkpoint-bundle-v1", MaximumResultBytes: 64 << 10},
			},
		},
		work.CheckpointDefinitionV2{
			ExternalEffects: []string{},
			Stages: []work.CheckpointStageV2{
				{StageID: "plan", Required: []work.CheckpointRequirementV2{{ID: "checkpoint", Codec: "json-v1", Schema: []byte(`{"type":"object"}`), MaximumBytes: 32 << 10}}},
				{StageID: "narrate", Required: []work.CheckpointRequirementV2{{ID: "checkpoint", Codec: "json-v1", Schema: []byte(`{"type":"object"}`), MaximumBytes: 32 << 10}}},
			},
		})
	if err != nil {
		return nil, ErrInvalid
	}
	family, err := queueconsumption.NewFamilyV1(spec.NativeRole, spec.AppRole)
	if err != nil {
		return nil, ErrInvalid
	}
	stage, err := queueconsumption.NewStageV1(checkpoint)
	if err != nil {
		return nil, ErrInvalid
	}
	selection, err := queueconsumption.NewSelectionV1(family, stage, spec.ContinuationDelay)
	if err != nil {
		return nil, ErrInvalid
	}
	paid, err := work.NewRegistration(work.Definition{
		ID: "prosody.briefing.script", Revision: "v1", PayloadCodec: "job-v1", MaximumAge: time.Hour,
		Stages: []work.Stage{
			{ID: "script", Profile: "openrouter-rewrite-v1", RequestCodec: "openrouter-chat-v1", ResultCodec: "script-v1", MaximumResultBytes: 1 << 20},
		},
	})
	if err != nil {
		return nil, ErrInvalid
	}
	paidDecl, err := paiddispatch.NewDeclarationV1(paid, "script")
	if err != nil {
		return nil, ErrInvalid
	}
	pubDecl, err := publicationtx.NewDeclarationV1(publicationtx.Declaration{
		Table:             ResourceTable,
		IDColumn:          "id",
		WorkspaceColumn:   "workspace_id",
		IncarnationColumn: "incarnation",
		VersionColumn:     "version",
		TombstoneColumn:   "tombstoned_at",
		PublicationColumn: "published_at",
	})
	if err != nil {
		return nil, ErrInvalid
	}
	audio, err := work.NewRegistration(work.Definition{
		ID: "prosody.briefing.audio", Revision: "v1", PayloadCodec: "job-v1", MaximumAge: time.Hour,
		Stages: []work.Stage{
			{ID: "audio", Profile: "openrouter-speech-v1", RequestCodec: "openrouter-speech-v1", ResultCodec: "audio-mpeg-v1", MaximumResultBytes: 64 << 20},
		},
	})
	if err != nil {
		return nil, ErrInvalid
	}
	audioDecl, err := paiddispatch.NewDeclarationV1(audio, "audio")
	if err != nil {
		return nil, ErrInvalid
	}
	audioPubDecl, err := publicationtx.NewDeclarationV1(publicationtx.Declaration{
		Table:             ResourceTable,
		IDColumn:          "id",
		WorkspaceColumn:   "workspace_id",
		IncarnationColumn: "incarnation",
		VersionColumn:     "version",
		TombstoneColumn:   "tombstoned_at",
		PublicationColumn: "audio_published_at",
	})
	if err != nil {
		return nil, ErrInvalid
	}
	out := &Plan{checkpoint: checkpoint, selection: selection, paid: paid, paidDecl: paidDecl, pubDecl: pubDecl, audio: audio, audioDecl: audioDecl, audioPubDecl: audioPubDecl, delay: spec.ContinuationDelay}
	out.self = out
	return out, nil
}

func (p *Plan) valid() bool {
	return p != nil && p.self == p && p.checkpoint != nil && p.selection != nil &&
		p.paid != nil && p.paidDecl != nil && p.pubDecl != nil &&
		p.audio != nil && p.audioDecl != nil && p.audioPubDecl != nil
}

// CheckpointDigest returns the frozen checkpoint registration digest. A digest
// is comparison identity, never authority.
func (p *Plan) CheckpointDigest() [32]byte {
	if !p.valid() {
		return [32]byte{}
	}
	return p.checkpoint.Digest()
}

// PaidDigest returns the frozen paid registration digest.
func (p *Plan) PaidDigest() [32]byte {
	if !p.valid() {
		return [32]byte{}
	}
	return p.paid.Digest()
}

// AudioDigest returns the frozen audio paid registration digest.
func (p *Plan) AudioDigest() [32]byte {
	if !p.valid() {
		return [32]byte{}
	}
	return p.audio.Digest()
}

// ContinuationDelay returns the declared whole-microsecond continuation delay.
func (p *Plan) ContinuationDelay() time.Duration {
	if !p.valid() {
		return 0
	}
	return p.delay
}
