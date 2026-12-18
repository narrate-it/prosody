package operations

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ajent-social/amos/app/workresolve"
	"github.com/ajent-social/amos/jobs/sqlstore"
	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

func testPlan(t *testing.T) *Plan {
	t.Helper()
	p, err := NewPlan(PlanSpec{NativeRole: "native_role", AppRole: "app_role", ContinuationDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewPlanFreezesDeclarations(t *testing.T) {
	p := testPlan(t)
	if p.CheckpointDigest() == ([32]byte{}) || p.PaidDigest() == ([32]byte{}) || p.AudioDigest() == ([32]byte{}) ||
		p.CheckpointDigest() == p.PaidDigest() || p.PaidDigest() == p.AudioDigest() || p.CheckpointDigest() == p.AudioDigest() {
		t.Fatal("frozen registration digests missing or conflated")
	}
	if p.ContinuationDelay() != time.Millisecond {
		t.Fatal("declared delay not disclosed")
	}
	again := testPlan(t)
	if again.CheckpointDigest() != p.CheckpointDigest() || again.PaidDigest() != p.PaidDigest() || again.AudioDigest() != p.AudioDigest() {
		t.Fatal("identical declarations produced different digests")
	}
	copied := *p
	if copied.valid() {
		t.Fatal("copied plan accepted as the frozen original")
	}
	var missing *Plan
	if missing.valid() || missing.CheckpointDigest() != ([32]byte{}) || missing.AudioDigest() != ([32]byte{}) || missing.ContinuationDelay() != 0 {
		t.Fatal("nil plan disclosed metadata")
	}
}

func TestNewPlanRefusesInvalidSpec(t *testing.T) {
	for _, spec := range []PlanSpec{
		{NativeRole: "native_role", AppRole: "app_role", ContinuationDelay: 0},
		{NativeRole: "native_role", AppRole: "app_role", ContinuationDelay: -time.Millisecond},
		{NativeRole: "native_role", AppRole: "app_role", ContinuationDelay: time.Microsecond / 2},
		{NativeRole: "", AppRole: "app_role", ContinuationDelay: time.Millisecond},
		{NativeRole: "native_role", AppRole: "", ContinuationDelay: time.Millisecond},
	} {
		if p, err := NewPlan(spec); p != nil || !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid plan spec admitted: %+v", spec)
		}
	}
}

func validConfig(t *testing.T) Config {
	t.Helper()
	store, err := provider.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		DB: &sql.DB{}, Store: &sqlstore.Store{}, Plan: testPlan(t),
		Transport: &stubTransport{fn: func(context.Context) (provider.RewriteResult, error) {
			return provider.RewriteResult{}, nil
		}},
		Speech: &stubSpeech{fn: func(context.Context) (provider.SpeechResult, error) {
			return provider.SpeechResult{}, nil
		}},
		KeySource: func(context.Context) (string, error) { return "test-key", nil },
		Artifacts: store, InstallationID: uuid.Must(uuid.NewV7()), ApplicationID: uuid.Must(uuid.NewV7()),
		Owner: "ops-worker", Lease: time.Minute,
	}
}

func TestNewRefusesInvalidConfig(t *testing.T) {
	base := validConfig(t)
	mutations := map[string]func(*Config){
		"nil-db":         func(c *Config) { c.DB = nil },
		"nil-store":      func(c *Config) { c.Store = nil },
		"nil-plan":       func(c *Config) { c.Plan = nil },
		"nil-transport":  func(c *Config) { c.Transport = nil },
		"nil-speech":     func(c *Config) { c.Speech = nil },
		"nil-keysource":  func(c *Config) { c.KeySource = nil },
		"nil-artifacts":  func(c *Config) { c.Artifacts = nil },
		"nil-install":    func(c *Config) { c.InstallationID = uuid.Nil },
		"nil-app":        func(c *Config) { c.ApplicationID = uuid.Nil },
		"empty-owner":    func(c *Config) { c.Owner = "" },
		"padded-owner":   func(c *Config) { c.Owner = " ops-worker" },
		"control-owner":  func(c *Config) { c.Owner = "ops\nworker" },
		"zero-lease":     func(c *Config) { c.Lease = 0 },
		"negative-retry": func(c *Config) { c.RetryAfter = -time.Second },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			cfg := base
			mutate(&cfg)
			if s, err := New(cfg); s != nil || !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid config admitted")
			}
		})
	}
	svc, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	if svc.retry != time.Second {
		t.Fatal("documented retry default not installed")
	}
	if _, ok := svc.probe.(conservativeProbe); !ok {
		t.Fatal("conservative default probe not installed")
	}
}

func TestSentinelWrapsTheExactSeam(t *testing.T) {
	if !errors.Is(ErrStageAdvanceBlocked, workresolve.ErrNextStageUnsupported) {
		t.Fatal("stage-advance sentinel does not wrap the precise AMOS seam refusal")
	}
	if errors.Is(ErrUnavailable, workresolve.ErrNextStageUnsupported) {
		t.Fatal("generic unavailable conflated with the seam refusal")
	}
}

func TestDecidePrior(t *testing.T) {
	digest := [32]byte{1}
	other := [32]byte{2}
	for _, tc := range []struct {
		name string
		rec  *AttemptRecord
		want priorDecision
	}{
		{"no-prior", nil, priorFresh},
		{"foreign-digest", &AttemptRecord{RequestSHA256: other}, priorRefuse},
		{"durable-artifact", &AttemptRecord{RequestSHA256: digest, ArtifactSHA256: "abc"}, priorReuse},
		{"no-effect-settled", &AttemptRecord{RequestSHA256: digest, Settlement: "no_effect"}, priorFresh},
		{"not-dispatched", &AttemptRecord{RequestSHA256: digest, Outcome: "not_dispatched"}, priorFresh},
		{"may-have-acted", &AttemptRecord{RequestSHA256: digest, Outcome: "may_have_acted"}, priorReconcileFirst},
		{"received-uncommitted", &AttemptRecord{RequestSHA256: digest, Outcome: "response_received"}, priorReconcileFirst},
		{"already-succeeded", &AttemptRecord{RequestSHA256: digest, Settlement: "succeeded"}, priorRefuse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decidePrior(tc.rec, digest); got != tc.want {
				t.Fatalf("prior decision %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCanonicalRequestCodec(t *testing.T) {
	req := paidRequest{Model: "m", Instructions: "i", Source: "s", MaxTokens: 32, PromptTokens: 10,
		PromptPriceMicroUSDPerMillion: 100, CompletionPriceMicroUSDPerMillion: 200}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(req)
	if err != nil || !bytes.Equal(b, again) {
		t.Fatal("canonical encoding is not byte-stable")
	}
	decoded, err := decodePaidRequest(b)
	if err != nil || decoded != req {
		t.Fatal("canonical round-trip lost fields")
	}
	if decoded.rewrite().MaxTokens != 32 || decoded.admission().PromptTokens != 10 ||
		decoded.admission().Price.CompletionMicroUSDPerMillion != 200 {
		t.Fatal("provider shaping lost fields")
	}
	for _, bad := range [][]byte{
		[]byte(`{"model":"m","extra":1}`),
		append(bytes.Clone(b), b...),
		[]byte(`{`),
	} {
		if _, err := decodePaidRequest(bad); !errors.Is(err, ErrInvalid) {
			t.Fatal("non-canonical request bytes admitted")
		}
	}
	p := testPlan(t)
	d1, err := p.paidDecl.DigestRequestV1(b)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := p.paidDecl.DigestRequestV1(append(bytes.Clone(b), ' '))
	if err != nil || d1 == d2 {
		t.Fatal("changed request bytes kept the admission digest")
	}
}

func TestFiniteMicro(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if !finiteMicro(base) || !finiteMicro(base.Add(time.Microsecond)) {
		t.Fatal("whole-microsecond instants refused")
	}
	if finiteMicro(base.Add(time.Nanosecond)) {
		t.Fatal("sub-microsecond instant admitted")
	}
	if finiteMicro(time.Time{}) {
		t.Fatal("zero instant admitted")
	}
}

func TestSubmitValidationRefusesBeforeSQL(t *testing.T) {
	svc, err := New(validConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	good := ScriptRequest{
		Workspace: uuid.Must(uuid.NewV7()), Title: "t", Model: "m", Source: "s",
		MaxTokens: 32, PromptTokens: 10, Deadline: time.Now().Add(time.Hour),
	}
	mutations := map[string]func(*ScriptRequest){
		"nil-workspace":  func(r *ScriptRequest) { r.Workspace = uuid.Nil },
		"empty-title":    func(r *ScriptRequest) { r.Title = "" },
		"empty-model":    func(r *ScriptRequest) { r.Model = "" },
		"empty-source":   func(r *ScriptRequest) { r.Source = "" },
		"zero-tokens":    func(r *ScriptRequest) { r.MaxTokens = 0 },
		"huge-tokens":    func(r *ScriptRequest) { r.MaxTokens = provider.MaxRewriteCompletionTokens + 1 },
		"zero-prompt":    func(r *ScriptRequest) { r.PromptTokens = 0 },
		"huge-prompt":    func(r *ScriptRequest) { r.PromptTokens = provider.MaxAdmissionTokens + 1 },
		"neg-price":      func(r *ScriptRequest) { r.Price.PromptMicroUSDPerMillion = -1 },
		"huge-price":     func(r *ScriptRequest) { r.Price.CompletionMicroUSDPerMillion = provider.MaxPriceMicroUSD + 1 },
		"huge-source":    func(r *ScriptRequest) { r.Source = strings.Repeat("x", provider.MaxSourceBytes+1) },
		"huge-instr":     func(r *ScriptRequest) { r.Instructions = strings.Repeat("x", provider.MaxInstructionsBytes+1) },
		"control-source": func(r *ScriptRequest) { r.Source = strings.Repeat("\x01", 100) },
		"zero-deadline":  func(r *ScriptRequest) { r.Deadline = time.Time{} },
		"bad-utf8":       func(r *ScriptRequest) { r.Source = "\xff" },
		"bad-audio": func(r *ScriptRequest) {
			r.Audio = &AudioIntent{Model: "m", Voice: "v", PromptTokens: 0, MaxCompletionTokens: 64}
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			req := good
			mutate(&req)
			if _, err := svc.SubmitScript(context.Background(), req); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid intake admitted before SQL")
			}
		})
	}
	for _, body := range []json.RawMessage{nil, []byte(`[]`), []byte(`{`), []byte(`"x"`)} {
		if _, err := svc.SubmitPlan(context.Background(), PlanRequest{Workspace: good.Workspace, Body: body, Deadline: good.Deadline}); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid plan intake admitted before SQL")
		}
	}
	// Audio intake bounds are refused before SQL (review finding 4).
	goodAudio := AudioRequest{
		Workspace: good.Workspace, ResourceID: uuid.Must(uuid.NewV7()), Model: "m", Voice: "v",
		PromptTokens: 32, MaxCompletionTokens: 64, Deadline: time.Now().Add(time.Hour),
	}
	audioMutations := map[string]func(*AudioRequest){
		"nil-workspace": func(r *AudioRequest) { r.Workspace = uuid.Nil },
		"nil-resource":  func(r *AudioRequest) { r.ResourceID = uuid.Nil },
		"empty-model":   func(r *AudioRequest) { r.Model = "" },
		"empty-voice":   func(r *AudioRequest) { r.Voice = "" },
		"zero-prompt":   func(r *AudioRequest) { r.PromptTokens = 0 },
		"huge-prompt":   func(r *AudioRequest) { r.PromptTokens = provider.MaxAdmissionTokens + 1 },
		"huge-compl":    func(r *AudioRequest) { r.MaxCompletionTokens = provider.MaxAdmissionTokens + 1 },
		"huge-price":    func(r *AudioRequest) { r.Price.PromptMicroUSDPerMillion = provider.MaxPriceMicroUSD + 1 },
		"zero-deadline": func(r *AudioRequest) { r.Deadline = time.Time{} },
	}
	for name, mutate := range audioMutations {
		t.Run("audio-"+name, func(t *testing.T) {
			req := goodAudio
			mutate(&req)
			if _, err := svc.SubmitAudio(context.Background(), req); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid audio intake admitted before SQL")
			}
		})
	}
}

func TestReadAndRunOneArgumentRefusals(t *testing.T) {
	svc, err := New(validConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	//nolint:staticcheck // SA1012: deliberate nil-context refusal control.
	if _, err := svc.ReadPublished(nil, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())); !errors.Is(err, ErrInvalid) {
		t.Fatal("nil context read admitted")
	}
	if _, err := svc.ReadPublished(context.Background(), uuid.Nil, uuid.Must(uuid.NewV7())); !errors.Is(err, ErrInvalid) {
		t.Fatal("nil workspace read admitted")
	}
	//nolint:staticcheck // SA1012: deliberate nil-context refusal control.
	if _, err := svc.RunOne(nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("nil context RunOne admitted")
	}
}

func TestConservativeProbeNeverAttests(t *testing.T) {
	report, err := conservativeProbe{}.Probe(context.Background(), "k", AttemptRecord{GenerationID: "g"})
	if err != nil || report.AttestedNoEffect || report.Cost != nil {
		t.Fatal("default probe attested or invented an observation")
	}
	if _, err := NewGenerationCostProbe(nil); !errors.Is(err, ErrInvalid) {
		t.Fatal("nil client probe admitted")
	}
	probe, err := NewGenerationCostProbe(provider.New())
	if err != nil {
		t.Fatal(err)
	}
	report, err = probe.Probe(context.Background(), "k", AttemptRecord{})
	if err != nil || report.AttestedNoEffect || report.Cost != nil {
		t.Fatal("metadata probe attested without a generation reference")
	}
}

// stubTransport is a hermetic stand-in for the paid provider transport. It
// never qualifies the live provider; live qualification is the provider
// module's separate operator gate.
type stubTransport struct {
	fn    func(context.Context) (provider.RewriteResult, error)
	calls *int
}

func (s *stubTransport) Rewrite(ctx context.Context, _ string, _ provider.RewriteRequest, _ provider.Admission) (provider.RewriteResult, error) {
	if s.calls != nil {
		(*s.calls)++
	}
	return s.fn(ctx)
}

// stubSpeech is a hermetic stand-in for the paid speech transport. It never
// qualifies the live provider; live qualification is a separate operator gate.
type stubSpeech struct {
	fn    func(context.Context) (provider.SpeechResult, error)
	calls *int
}

func (s *stubSpeech) Synthesize(ctx context.Context, _ string, _ provider.SpeechRequest, _ provider.Admission) (provider.SpeechResult, error) {
	if s.calls != nil {
		(*s.calls)++
	}
	return s.fn(ctx)
}
