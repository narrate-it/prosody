package operations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ajent-social/amos/app/workresolve"
	"github.com/ajent-social/amos/jobs"
	"github.com/ajent-social/amos/jobs/sqlstore"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/narrate-it/prosody/backend/provider"
)

// Real-service evidence uses a disposable DATABASE (the guarded lease/witness
// SQL addresses public.amos_jobs) on an operator-supplied disposable PostgreSQL
// server whose role may CREATE/DROP DATABASE. The jobs fragment is read from
// the EXACT pinned AMOS checkout resolved by the Go workspace; the app-owned
// tables come from ApplySchema. This is actual PostgreSQL, not a fixture
// stand-in for a live provider: the transport is a stub and no paid call is
// made. It qualifies the composition and its precise #563 dependency refusal
// only; it grants no native source/F/COMMIT authority.
//
// Prerequisite: PROSODY_OPERATIONS_TEST_DATABASE_URL. Without it these tests
// skip loudly; the hermetic suite still runs.
const opsDatabaseURLEnv = "PROSODY_OPERATIONS_TEST_DATABASE_URL"

func newOpsDB(t *testing.T) (*sql.DB, *sqlstore.Store) {
	t.Helper()
	value := os.Getenv(opsDatabaseURLEnv)
	if value == "" {
		t.Skipf("%s not set: real-service composition tests require a disposable PostgreSQL server (role with CREATEDB)", opsDatabaseURLEnv)
	}
	adminConfig, err := pgx.ParseConfig(value)
	if err != nil {
		t.Fatalf("parse %s: %v", opsDatabaseURLEnv, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	adminDB := stdlib.OpenDB(*adminConfig)
	if err := adminDB.PingContext(ctx); err != nil {
		_ = adminDB.Close()
		t.Fatalf("connect to PostgreSQL test server: %v", err)
	}
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		_ = adminDB.Close()
		t.Fatal(err)
	}
	name := "prosody_ops_" + hex.EncodeToString(suffix[:])
	if _, err := adminDB.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		_ = adminDB.Close()
		t.Fatalf("create disposable test database (role needs CREATEDB): %v", err)
	}
	testConfig := adminConfig.Copy()
	testConfig.Database = name
	db := stdlib.OpenDB(*testConfig)
	t.Cleanup(func() {
		_ = db.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		if _, err := adminDB.ExecContext(dropCtx, "DROP DATABASE IF EXISTS "+name); err != nil {
			t.Errorf("drop disposable database %s: %v", name, err)
		}
		_ = adminDB.Close()
	})
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect to disposable database: %v", err)
	}
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/ajent-social/amos").Output()
	if err != nil {
		t.Fatalf("resolve pinned AMOS checkout via go workspace: %v", err)
	}
	fragment, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "migrations", "fragments", "jobs.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(fragment), ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("apply jobs fragment: %v", err)
		}
	}
	if err := ApplySchema(ctx, db); err != nil {
		t.Fatalf("apply application schema: %v", err)
	}
	store, err := sqlstore.New(db, sqlstore.Config{MaxPayloadBytes: 1 << 20, MaxAttempts: 3, MaxReconciliationAttempts: 4, MaxLease: time.Minute, MaxRetryDelay: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return db, store
}

type opsFixture struct {
	db           *sql.DB
	store        *sqlstore.Store
	svc          *Service
	workspace    uuid.UUID
	calls        int
	audioCalls   int
	transport    *stubTransport
	speech       *stubSpeech
	probe        *stubProbe
	artifactRoot string
}

type stubProbe struct {
	attestNoEffect bool
	cost           *provider.GenerationCost
}

func (p *stubProbe) Probe(context.Context, string, AttemptRecord) (ProbeReport, error) {
	return ProbeReport{Cost: p.cost, AttestedNoEffect: p.attestNoEffect}, nil
}

func newOpsFixture(t *testing.T, lease time.Duration) *opsFixture {
	t.Helper()
	db, store := newOpsDB(t)
	root := t.TempDir()
	artifacts, err := provider.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	f := &opsFixture{db: db, store: store, workspace: uuid.Must(uuid.NewV7()), probe: &stubProbe{}, artifactRoot: root}
	f.transport = &stubTransport{calls: &f.calls, fn: func(context.Context) (provider.RewriteResult, error) {
		return successResult(), nil
	}}
	f.speech = &stubSpeech{calls: &f.audioCalls, fn: func(context.Context) (provider.SpeechResult, error) {
		return speechSuccessResult(), nil
	}}
	svc, err := New(Config{
		DB: db, Store: store, Plan: testPlan(t), Transport: f.transport, Speech: f.speech,
		KeySource: func(context.Context) (string, error) { return "test-key", nil },
		Artifacts: artifacts, Probe: f.probe,
		InstallationID: uuid.Must(uuid.NewV7()), ApplicationID: uuid.Must(uuid.NewV7()),
		Owner: "ops-worker", Lease: lease, RetryAfter: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

func successResult() provider.RewriteResult {
	return provider.RewriteResult{
		Outcome: provider.Outcome{State: provider.ResponseReceived, GenerationID: "gen-1", RequestID: "req-1", PromptTokens: 10, CompletionTokens: 20},
		Text:    "hello briefing", ChargedTokens: 30, ChargedMicroUSD: 5, ChargeBasis: provider.BasisActual,
	}
}

// speechSuccessResult is a hermetic stand-in for a usable mp3 response. The
// bytes are NOT a real mp3 and never qualify playback; live provider
// qualification is a separate operator gate.
func speechSuccessResult() provider.SpeechResult {
	return provider.SpeechResult{
		Outcome:     provider.Outcome{State: provider.ResponseReceived, GenerationID: "gen-audio-1", RequestID: "req-audio-1"},
		Audio:       []byte("fixture-audio-bytes"),
		ContentType: "audio/mpeg", ChargedMicroUSD: 7, ChargeBasis: provider.BasisReserved,
	}
}

func (f *opsFixture) submitAudio(t *testing.T, resource uuid.UUID) Submission {
	t.Helper()
	sub, err := f.svc.SubmitAudio(context.Background(), AudioRequest{
		Workspace: f.workspace, ResourceID: resource, Model: "test-speech-model", Voice: "test-voice",
		PromptTokens: 32, MaxCompletionTokens: 64,
		Price:    provider.Price{PromptMicroUSDPerMillion: 100, CompletionMicroUSDPerMillion: 200},
		Deadline: time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func unknownResult() (provider.RewriteResult, error) {
	r := provider.RewriteResult{
		Outcome:       provider.Outcome{State: provider.MayHaveActed, GenerationID: "gen-2", RequestID: "req-2"},
		ChargedTokens: 40, ChargedMicroUSD: 9, ChargeBasis: provider.BasisReserved,
	}
	return r, &provider.AttemptError{Outcome: r.Outcome, Cause: errors.New("transport lost")}
}

func (f *opsFixture) submitScript(t *testing.T) Submission {
	t.Helper()
	sub, err := f.svc.SubmitScript(context.Background(), ScriptRequest{
		Workspace: f.workspace, Title: "morning briefing", Model: "test-model", Instructions: "condense",
		Source: "source material", MaxTokens: 64, PromptTokens: 16,
		Price:    provider.Price{PromptMicroUSDPerMillion: 100, CompletionMicroUSDPerMillion: 200},
		Deadline: time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func (f *opsFixture) jobSnapshot(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var out string
	if err := f.db.QueryRow(`SELECT status||'|'||fence_token||'|'||attempt_count||'|'||reconciliation_attempt_count||'|'||coalesce(lease_owner,'')||'|'||manual_review FROM public.amos_jobs WHERE id=$1`, id).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *opsFixture) runOne(t *testing.T) (Report, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return f.svc.RunOne(ctx)
}

// The single-stage paid script journey: submit -> dispatch admission around
// the stub transport -> durable journal BEFORE transport -> artifact ->
// completion+publication in ONE transaction -> committed receipt -> published
// read. The audio lane (TestAudioJourneyPublishesAndReads) composes the same
// paid single-stage pattern; the checkpoint-family plan lane remains blocked
// at the repo-internal settled admission seam.
func TestScriptJourneyPublishesAndReads(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	if _, err := f.svc.ReadPublished(context.Background(), f.workspace, sub.Resource.ID); !errors.Is(err, ErrUnpublished) {
		t.Fatal("unpublished resource served before publication")
	}
	report, err := f.runOne(t)
	if err != nil || !report.Processed || report.Outcome != "published" || report.Receipt == nil {
		t.Fatalf("script journey did not publish (report=%+v err=%v)", report, err)
	}
	r := report.Receipt
	if r.JobID != sub.Job.ID || r.Action != jobs.ActionExecute || r.FenceToken != 1 ||
		r.ResourceID != sub.Resource.ID || r.Workspace != f.workspace || r.Incarnation != sub.Resource.Incarnation ||
		r.PriorVersion != 2 || r.PublishedVersion != 3 {
		t.Fatalf("receipt facts mismatch: %+v", r)
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); snap != "succeeded|1|1|0||false" {
		t.Fatalf("committed journey left unexpected job state %q", snap)
	}
	rec, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || rec == nil {
		t.Fatalf("journal missing: %v", err)
	}
	if rec.Settlement != "succeeded" || rec.ReceiptJSON == nil || rec.CommittedAt == nil ||
		rec.ArtifactSHA256 == "" || rec.Outcome != "response_received" || rec.RequestSHA256 != sub.RequestSHA ||
		string(rec.RequestBytes) != string(sub.RequestBytes) {
		t.Fatalf("journal evidence incomplete: %+v", rec)
	}
	if f.calls != 1 {
		t.Fatalf("expected exactly one paid transport call, got %d", f.calls)
	}
	out, err := f.svc.ReadPublished(context.Background(), f.workspace, sub.Resource.ID)
	if err != nil || string(out.Script) != "hello briefing" || out.Manifest.Kind != provider.KindScript ||
		out.Manifest.GenerationID != "gen-1" || !out.PublishedAt.Equal(r.PublishedAt) {
		t.Fatalf("published read mismatch: %+v err=%v", out, err)
	}
	if _, err := f.svc.ReadPublished(context.Background(), uuid.Must(uuid.NewV7()), sub.Resource.ID); !errors.Is(err, ErrUnpublished) {
		t.Fatal("foreign workspace read served")
	}
	report, err = f.runOne(t)
	if err != nil || report.Processed {
		t.Fatal("idle queue did not report idle")
	}
}

// The plan lane reaches EXACTLY the missing native seam: the guarded
// continuation write, one-use witness consumption and app-declared checkpoint
// succeed provisionally, then AdmitNextStageTxV1 refuses with
// ErrNextStageUnsupported (AMOS #563). The whole transaction rolls back and a
// safe retry preserves the original bounds; repeating reaches the same refusal.
// The single-stage paid audio journey: script publication first, then audio
// intake bound to the exact published script bytes -> dispatch admission
// around the stub speech transport -> durable journal BEFORE transport ->
// artifact -> completion+publication in ONE transaction -> committed receipt
// -> published audio read. The fixture bytes are NOT a real mp3; live provider
// and playback qualification remain separate operator gates.
func TestAudioJourneyPublishesAndReads(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	script := f.submitScript(t)
	if _, err := f.svc.SubmitAudio(context.Background(), AudioRequest{
		Workspace: f.workspace, ResourceID: script.Resource.ID, Model: "m", Voice: "v",
		PromptTokens: 32, MaxCompletionTokens: 64, Deadline: time.Now().UTC().Add(time.Hour),
	}); !errors.Is(err, ErrUnpublished) {
		t.Fatal("audio intake admitted before script publication")
	}
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" {
		t.Fatalf("script stage did not publish: %+v %v", report, err)
	}
	sub := f.submitAudio(t, script.Resource.ID)
	if _, err := f.svc.ReadPublishedAudio(context.Background(), f.workspace, script.Resource.ID); !errors.Is(err, ErrUnpublished) {
		t.Fatal("unpublished audio served before publication")
	}
	report, err := f.runOne(t)
	if err != nil || !report.Processed || report.Kind != KindAudio || report.Outcome != "published" || report.Receipt == nil {
		t.Fatalf("audio journey did not publish (report=%+v err=%v)", report, err)
	}
	r := report.Receipt
	if r.JobID != sub.Job.ID || r.Action != jobs.ActionExecute || r.FenceToken != 1 ||
		r.ResourceID != script.Resource.ID || r.Workspace != f.workspace || r.Incarnation != script.Resource.Incarnation ||
		r.PriorVersion != 4 || r.PublishedVersion != 5 {
		t.Fatalf("audio receipt facts mismatch: %+v", r)
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); snap != "succeeded|1|1|0||false" {
		t.Fatalf("committed audio journey left unexpected job state %q", snap)
	}
	rec, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || rec == nil {
		t.Fatalf("audio journal missing: %v", err)
	}
	if rec.Settlement != "succeeded" || rec.ReceiptJSON == nil || rec.CommittedAt == nil ||
		rec.ArtifactSHA256 == "" || rec.Outcome != "response_received" || rec.RequestSHA256 != sub.RequestSHA ||
		string(rec.RequestBytes) != string(sub.RequestBytes) || rec.ChargeBasis != string(provider.BasisReserved) {
		t.Fatalf("audio journal evidence incomplete: %+v", rec)
	}
	if f.audioCalls != 1 || f.calls != 1 {
		t.Fatalf("expected exactly one speech and one rewrite call, got %d/%d", f.audioCalls, f.calls)
	}
	out, err := f.svc.ReadPublishedAudio(context.Background(), f.workspace, script.Resource.ID)
	if err != nil || string(out.Audio) != "fixture-audio-bytes" || out.Manifest.Kind != provider.KindAudio ||
		out.Manifest.GenerationID != "gen-audio-1" || !out.PublishedAt.Equal(r.PublishedAt) {
		t.Fatalf("published audio read mismatch: %+v err=%v", out, err)
	}
	if _, err := f.svc.ReadPublishedAudio(context.Background(), uuid.Must(uuid.NewV7()), script.Resource.ID); !errors.Is(err, ErrUnpublished) {
		t.Fatal("foreign workspace audio read served")
	}
	if _, err := f.svc.SubmitAudio(context.Background(), AudioRequest{
		Workspace: f.workspace, ResourceID: script.Resource.ID, Model: "m", Voice: "v",
		PromptTokens: 32, MaxCompletionTokens: 64, Deadline: time.Now().UTC().Add(time.Hour),
	}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("second audio intake admitted after audio publication")
	}
	if report, err := f.runOne(t); err != nil || report.Processed {
		t.Fatal("idle queue did not report idle")
	}
}

// Application-owned chaining: a script intake with an audio intent submits the
// audio job as a fresh intake ONLY after the script publication's known COMMIT,
// and the sole worker then publishes the audio on the next claim.
func TestAudioChainingFromScriptIntake(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub, err := f.svc.SubmitScript(context.Background(), ScriptRequest{
		Workspace: f.workspace, Title: "chained briefing", Model: "test-model", Instructions: "condense",
		Source: "source material", MaxTokens: 64, PromptTokens: 16,
		Price:    provider.Price{PromptMicroUSDPerMillion: 100, CompletionMicroUSDPerMillion: 200},
		Deadline: time.Now().UTC().Add(time.Hour),
		Audio: &AudioIntent{Model: "test-speech-model", Voice: "test-voice", PromptTokens: 32, MaxCompletionTokens: 64,
			PromptPriceMicroUSDPerMillion: 100, CompletionPriceMicroUSDPerMillion: 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.runOne(t)
	if err != nil || report.Outcome != "published" || report.AudioJob == uuid.Nil {
		t.Fatalf("script publication did not chain the audio intake: %+v %v", report, err)
	}
	if f.audioCalls != 0 {
		t.Fatal("speech transport called before the audio job was claimed")
	}
	audioJobID := report.AudioJob
	report, err = f.runOne(t)
	if err != nil || report.Kind != KindAudio || report.Outcome != "published" || report.JobID != audioJobID {
		t.Fatalf("chained audio job did not publish: %+v %v", report, err)
	}
	out, err := f.svc.ReadPublishedAudio(context.Background(), f.workspace, sub.Resource.ID)
	if err != nil || string(out.Audio) != "fixture-audio-bytes" {
		t.Fatalf("chained published audio read mismatch: %+v err=%v", out, err)
	}
	if f.calls != 1 || f.audioCalls != 1 {
		t.Fatalf("expected one rewrite and one speech call, got %d/%d", f.calls, f.audioCalls)
	}
}

// Regression (review finding 1): after a terminal audio failure the manual
// intake is admitted again under a fresh idempotency key (a stable per-resource
// key would return the dead job forever). The pending-job guard still refuses a
// second intake while the first attempt is queued.
func TestAudioRetryAfterTerminalFailure(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	script := f.submitScript(t)
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" {
		t.Fatalf("script stage did not publish: %+v %v", report, err)
	}
	// First audio attempt: complete response, unusable (non-MPEG) output -> KNOWN
	// terminal failure, job dead, audio_published_at stays NULL.
	f.speech.fn = func(context.Context) (provider.SpeechResult, error) {
		return provider.SpeechResult{Outcome: provider.Outcome{State: provider.ResponseReceived, GenerationID: "gen-bad"}, Audio: []byte("x"), ContentType: "audio/ogg"}, nil
	}
	bad := f.submitAudio(t, script.Resource.ID)
	if report, err := f.runOne(t); err != nil || report.Outcome != "rejected" {
		t.Fatalf("unusable audio output was not a terminal rejection: %+v %v", report, err)
	}
	if snap := f.jobSnapshot(t, bad.Job.ID); snap != "dead|1|1|0||false" {
		t.Fatalf("rejected audio job not dead: %q", snap)
	}
	// Retry after the terminal failure must be admitted (fresh key) and publish.
	f.speech.fn = func(context.Context) (provider.SpeechResult, error) { return speechSuccessResult(), nil }
	good := f.submitAudio(t, script.Resource.ID)
	if good.Job.ID == bad.Job.ID {
		t.Fatal("retry reused the dead job instead of a fresh intake")
	}
	if report, err := f.runOne(t); err != nil || report.Kind != KindAudio || report.Outcome != "published" {
		t.Fatalf("audio retry did not publish: %+v %v", report, err)
	}
	if out, err := f.svc.ReadPublishedAudio(context.Background(), f.workspace, script.Resource.ID); err != nil || string(out.Audio) != "fixture-audio-bytes" {
		t.Fatalf("retry published audio read mismatch: %+v %v", out, err)
	}
	if f.audioCalls != 2 {
		t.Fatalf("expected two speech attempts (one rejected, one published), got %d", f.audioCalls)
	}
}

// Regression (review finding 1): a second audio intake while the first attempt
// is still pending is refused (no second paid dispatch); after publication the
// intake is refused as already-published.
func TestAudioPendingGuard(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	script := f.submitScript(t)
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" {
		t.Fatalf("script stage did not publish: %+v %v", report, err)
	}
	first := f.submitAudio(t, script.Resource.ID)
	if _, err := f.svc.SubmitAudio(context.Background(), AudioRequest{
		Workspace: f.workspace, ResourceID: script.Resource.ID, Model: "m", Voice: "v",
		PromptTokens: 32, MaxCompletionTokens: 64, Deadline: time.Now().UTC().Add(time.Hour),
	}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("second intake admitted while the first audio job is pending")
	}
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" || report.JobID != first.Job.ID {
		t.Fatalf("first audio job did not publish: %+v %v", report, err)
	}
	if _, err := f.svc.SubmitAudio(context.Background(), AudioRequest{
		Workspace: f.workspace, ResourceID: script.Resource.ID, Model: "m", Voice: "v",
		PromptTokens: 32, MaxCompletionTokens: 64, Deadline: time.Now().UTC().Add(time.Hour),
	}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("intake admitted after audio publication")
	}
	if f.audioCalls != 1 {
		t.Fatalf("pending guard allowed a second paid dispatch: %d", f.audioCalls)
	}
}

// Regression (review finding 2): a source at the documented maximum enqueues and
// publishes (the payload bound covers the base64-expanded canonical request); an
// oversized source is refused at intake before any resource row is inserted.
func TestScriptSourceBounds(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	if _, err := f.svc.SubmitScript(context.Background(), ScriptRequest{
		Workspace: f.workspace, Title: "oversized", Model: "m", Source: strings.Repeat("x", provider.MaxSourceBytes+1),
		MaxTokens: 64, PromptTokens: 16, Deadline: time.Now().UTC().Add(time.Hour),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatal("oversized source admitted at intake")
	}
	var rows int
	if err := f.db.QueryRow(`SELECT count(*) FROM public.app_briefing_resources`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("oversized intake orphaned a resource row: rows=%d err=%v", rows, err)
	}
	sub, err := f.svc.SubmitScript(context.Background(), ScriptRequest{
		Workspace: f.workspace, Title: "maximal", Model: "m", Source: strings.Repeat("x", provider.MaxSourceBytes),
		MaxTokens: 64, PromptTokens: 16, Deadline: time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("maximum-size source refused at intake/enqueue: %v", err)
	}
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" || report.JobID != sub.Job.ID {
		t.Fatalf("maximum-size source journey did not publish: %+v %v", report, err)
	}
}

// Regression (delta review finding 3): concurrent audio intakes for one resource
// are serialized by the row lock + pending guard; exactly one is admitted and one
// paid dispatch occurs (no race into a second dispatch).
func TestAudioConcurrentIntake(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	script := f.submitScript(t)
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" {
		t.Fatalf("script stage did not publish: %+v %v", report, err)
	}
	const n = 12
	var wg sync.WaitGroup
	var admitted int64
	var mu sync.Mutex
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.svc.SubmitAudio(context.Background(), AudioRequest{
				Workspace: f.workspace, ResourceID: script.Resource.ID, Model: "m", Voice: "v",
				PromptTokens: 32, MaxCompletionTokens: 64, Deadline: time.Now().UTC().Add(time.Hour),
			})
			if err == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
			} else if !errors.Is(err, ErrUnavailable) {
				t.Errorf("concurrent intake refused with unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if admitted != 1 {
		t.Fatalf("expected exactly one admitted concurrent intake, got %d", admitted)
	}
	var jobsCount int
	if err := f.db.QueryRow(`SELECT count(*) FROM public.amos_jobs WHERE kind=$1`, KindAudio).Scan(&jobsCount); err != nil || jobsCount != 1 {
		t.Fatalf("expected one audio job row, got %d (err=%v)", jobsCount, err)
	}
	if report, err := f.runOne(t); err != nil || report.Outcome != "published" {
		t.Fatalf("concurrent audio job did not publish: %+v %v", report, err)
	}
	if f.audioCalls != 1 {
		t.Fatalf("concurrent intakes caused %d paid dispatches, want 1", f.audioCalls)
	}
}

func TestPlanAdvanceRefusesAtSeam(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	ctx := context.Background()
	sub, err := f.svc.SubmitPlan(ctx, PlanRequest{Workspace: f.workspace, Body: []byte(`{"plan":"draft"}`), Deadline: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		report, err := f.runOne(t)
		if !errors.Is(err, ErrStageAdvanceBlocked) || !errors.Is(err, workresolve.ErrNextStageUnsupported) {
			t.Fatalf("attempt %d did not refuse at the precise seam: %v", attempt, err)
		}
		if report.Outcome != "stage_blocked" {
			t.Fatalf("attempt %d outcome %q", attempt, report.Outcome)
		}
		// Each claim itself advances fence/attempt by one; the rolled-back
		// continuation and safe retry must add NOTHING beyond the claim.
		want := fmt.Sprintf("queued|%d|%d|0||false", attempt+1, attempt+1)
		if snap := f.jobSnapshot(t, sub.Job.ID); snap != want {
			t.Fatalf("attempt %d changed original bounds: %q (want %q)", attempt, snap, want)
		}
		var checkpoints int
		if err := f.db.QueryRow(`SELECT count(*) FROM public.app_stage_checkpoints`).Scan(&checkpoints); err != nil || checkpoints != 0 {
			t.Fatalf("refused advance persisted a checkpoint (n=%d err=%v)", checkpoints, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if f.calls != 0 {
		t.Fatal("plan lane made a paid call")
	}
}

// UNKNOWN settlement, then same-identity reconciliation: the Reconcile claim
// rebinds the ORIGINAL journaled attempt (never a fresh dispatch); an explicit
// application no-effect attestation requeues under the existing semantics and
// only the NEXT Execute admits a NEW original identity.
func TestUnknownReconcileNoEffectThenFreshDispatch(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	f.transport.fn = func(context.Context) (provider.RewriteResult, error) { return unknownResult() }
	report, err := f.runOne(t)
	if err != nil || report.Outcome != "unknown" {
		t.Fatalf("may-have-acted did not settle UNKNOWN (report=%+v err=%v)", report, err)
	}
	original, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || original == nil || original.Outcome != "may_have_acted" || original.Settlement != "unknown" {
		t.Fatalf("journal did not record the original UNKNOWN attempt: %+v err=%v", original, err)
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); !strings.HasPrefix(snap, "unknown|1|1|0|") {
		t.Fatalf("UNKNOWN not committed: %q", snap)
	}
	time.Sleep(5 * time.Millisecond)
	f.probe.attestNoEffect = true
	report, err = f.runOne(t)
	if err != nil || report.Outcome != "no_effect" || report.Action != jobs.ActionReconcile || report.AttemptID != original.AttemptID {
		t.Fatalf("reconciliation did not rebind the original identity (report=%+v err=%v)", report, err)
	}
	if f.calls != 1 {
		t.Fatalf("reconciliation dispatched a paid call (calls=%d)", f.calls)
	}
	after, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || after.AttemptID != original.AttemptID || after.Settlement != "no_effect" {
		t.Fatalf("reconciliation replaced the journaled identity: %+v err=%v", after, err)
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); snap != "queued|2|1|1||false" {
		t.Fatalf("no-effect requeue changed bounds: %q", snap)
	}
	time.Sleep(5 * time.Millisecond)
	f.transport.fn = func(context.Context) (provider.RewriteResult, error) { return successResult(), nil }
	report, err = f.runOne(t)
	if err != nil || report.Outcome != "published" || report.Action != jobs.ActionExecute {
		t.Fatalf("fresh dispatch after no-effect did not publish (report=%+v err=%v)", report, err)
	}
	fresh, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || fresh.AttemptID == original.AttemptID {
		t.Fatal("fresh Execute reused the settled attempt identity")
	}
	if f.calls != 2 {
		t.Fatalf("expected two paid calls total, got %d", f.calls)
	}
}

// Without a no-effect attestation, reconciliation stays UNKNOWN under the
// ORIGINAL identity until the reconciliation budget routes to manual review.
// No fresh paid call ever happens.
func TestUnknownReconcileStaysUnknownWithoutAttestation(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	f.transport.fn = func(context.Context) (provider.RewriteResult, error) { return unknownResult() }
	if report, err := f.runOne(t); err != nil || report.Outcome != "unknown" {
		t.Fatalf("initial UNKNOWN failed: %v", err)
	}
	original, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || original == nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		time.Sleep(5 * time.Millisecond)
		report, err := f.runOne(t)
		if err != nil || report.Outcome != "unknown" || report.Action != jobs.ActionReconcile || report.AttemptID != original.AttemptID {
			t.Fatalf("reconcile %d did not stay UNKNOWN under the original identity (report=%+v err=%v)", i, report, err)
		}
	}
	var manual bool
	if err := f.db.QueryRow(`SELECT manual_review FROM public.amos_jobs WHERE id=$1`, sub.Job.ID).Scan(&manual); err != nil || !manual {
		t.Fatalf("exhausted reconciliation budget did not route to manual review (err=%v)", err)
	}
	if report, err := f.runOne(t); err != nil || report.Processed {
		t.Fatal("manual-review job was claimed again")
	}
	if f.calls != 1 {
		t.Fatalf("unresolved reconciliation made paid calls (calls=%d)", f.calls)
	}
}

// Crash between the durable artifact Put and the queue COMMIT: the lease
// expires, the repository converts the external-effect job to UNKNOWN, and the
// Reconcile claim recovers the journaled artifact under the ORIGINAL identity
// and publishes WITHOUT a second paid call.
func TestCrashAfterArtifactRecoversViaReconcile(t *testing.T) {
	f := newOpsFixture(t, time.Second)
	sub := f.submitScript(t)
	f.transport.fn = func(ctx context.Context) (provider.RewriteResult, error) {
		// Hold the borrowed transaction past the lease so the mandatory held
		// completion refuses AFTER the artifact and journal are durable.
		select {
		case <-time.After(1200 * time.Millisecond):
		case <-ctx.Done():
			return provider.RewriteResult{}, ctx.Err()
		}
		return successResult(), nil
	}
	if _, err := f.runOne(t); err == nil {
		t.Fatal("expired-lease completion unexpectedly committed")
	}
	rec, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || rec == nil || rec.ArtifactSHA256 == "" || rec.Settlement != "" || rec.ReceiptJSON != nil {
		t.Fatalf("crash left wrong journal evidence: %+v err=%v", rec, err)
	}
	var published sql.NullTime
	if err := f.db.QueryRow(`SELECT published_at FROM public.app_briefing_resources WHERE id=$1`, sub.Resource.ID).Scan(&published); err != nil || published.Valid {
		t.Fatal("rolled-back transaction published the resource")
	}
	time.Sleep(50 * time.Millisecond)
	report, err := f.runOne(t)
	if err != nil || report.Outcome != "published" || report.Action != jobs.ActionReconcile || report.AttemptID != rec.AttemptID {
		t.Fatalf("same-identity recovery did not publish (report=%+v err=%v)", report, err)
	}
	if f.calls != 1 {
		t.Fatalf("recovery dispatched a second paid call (calls=%d)", f.calls)
	}
	out, err := f.svc.ReadPublished(context.Background(), f.workspace, sub.Resource.ID)
	if err != nil || string(out.Script) != "hello briefing" {
		t.Fatalf("recovered publication unreadable: %v", err)
	}
}

// A real budget ledger refusal is NotDispatched with ErrBudgetExhausted and
// ZERO HTTP requests: the composition retries safely and journals the local
// refusal. The real provider client is bound but never dials.
func TestBudgetExhaustionRefusesWithoutDispatch(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	ledger, err := provider.NewLedger(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	real := provider.NewProvider(provider.New(), ledger)
	f.svc.transport = real
	sub := f.submitScript(t)
	report, err := f.runOne(t)
	if !errors.Is(err, provider.ErrBudgetExhausted) || report.Outcome != "not_dispatched" {
		t.Fatalf("budget refusal not surfaced (report=%+v err=%v)", report, err)
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); snap != "queued|1|1|0||false" {
		t.Fatalf("budget refusal changed bounds: %q", snap)
	}
	rec, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || rec == nil || rec.Outcome != "not_dispatched" || rec.ArtifactSHA256 != "" {
		t.Fatalf("budget refusal journal wrong: %+v err=%v", rec, err)
	}
	if tokens, cost := ledger.Spent(); tokens != 0 || cost != 0 {
		t.Fatal("not-dispatched attempt charged the ledger")
	}
}

// A complete but unusable provider response is a KNOWN failure: legacy generic
// terminal settlement, journal evidence kept, no retry and no UNKNOWN.
func TestRejectedOutputIsTerminal(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	f.transport.fn = func(context.Context) (provider.RewriteResult, error) {
		r := successResult()
		r.Text = ""
		return r, &provider.AttemptError{Outcome: r.Outcome, Cause: errors.New("invalid rewrite response")}
	}
	report, err := f.runOne(t)
	if err == nil || report.Outcome != "rejected" {
		t.Fatalf("rejected output not terminal (report=%+v err=%v)", report, err)
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); snap != "dead|1|1|0||false" {
		t.Fatalf("rejected output state wrong: %q", snap)
	}
	rec, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || rec == nil || rec.Outcome != "rejected" || rec.ArtifactSHA256 != "" {
		t.Fatalf("rejected output journal wrong: %+v err=%v", rec, err)
	}
}

// A Reconcile claim without any journaled identity can never admit an
// admission or invent one: it stays UNKNOWN under the existing semantics.
func TestReconcileWithoutJournalStaysUnknown(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	job, found, err := f.store.Claim(context.Background(), "ops-worker", time.Minute)
	if err != nil || !found || job.ID != sub.Job.ID {
		t.Fatal("claim unavailable")
	}
	if err := f.store.Resolve(context.Background(), job, "ops-worker", jobs.Resolution{Kind: jobs.ResolutionUnknown}); err != nil {
		t.Fatal(err)
	}
	report, err := f.runOne(t)
	if err != nil || report.Outcome != "unknown" || report.Action != jobs.ActionReconcile || report.AttemptID != uuid.Nil {
		t.Fatalf("journal-less reconcile invented evidence (report=%+v err=%v)", report, err)
	}
	if f.calls != 0 {
		t.Fatal("journal-less reconcile made a paid call")
	}
}

// The composition is the sole worker: while it holds the claim, no second
// claim is available through the same repository.
func TestSoleWorkerClaimExclusivity(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	job, found, err := f.store.Claim(context.Background(), "ops-worker", time.Minute)
	if err != nil || !found {
		t.Fatal("first claim unavailable")
	}
	if _, found, err := f.store.Claim(context.Background(), "other-worker", time.Minute); err != nil || found {
		t.Fatal("second concurrent claim found work")
	}
	if err := f.store.Resolve(context.Background(), job, "ops-worker", jobs.Resolution{Kind: jobs.ResolutionRetrySafe}); err != nil {
		t.Fatal(err)
	}
	_ = sub
}

// Publication refusals fence correctly: a tombstoned resource cannot publish,
// and the read path refuses tombstoned and corrupted-content rows uniformly.
func TestPublicationFencesAndReadRefusals(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	if _, err := f.db.Exec(`UPDATE public.app_briefing_resources SET tombstoned_at=clock_timestamp() WHERE id=$1`, sub.Resource.ID); err != nil {
		t.Fatal(err)
	}
	report, err := f.runOne(t)
	if err == nil || report.Outcome == "published" {
		t.Fatal("tombstoned resource published")
	}
	var published sql.NullTime
	if err := f.db.QueryRow(`SELECT published_at FROM public.app_briefing_resources WHERE id=$1`, sub.Resource.ID).Scan(&published); err != nil || published.Valid {
		t.Fatal("refused publication wrote the publication column")
	}
	if snap := f.jobSnapshot(t, sub.Job.ID); !strings.HasPrefix(snap, "leased|1|1|0|ops-worker") {
		t.Fatalf("refused publication changed job state: %q", snap)
	}
	// Heal the tombstone, let the lease stand: the same claim retries in-tx.
	if _, err := f.db.Exec(`UPDATE public.app_briefing_resources SET tombstoned_at=NULL WHERE id=$1`, sub.Resource.ID); err != nil {
		t.Fatal(err)
	}
	// The journal now holds a durable artifact from the refused attempt; a
	// fresh Execute would reuse it. Force the claim to continue via reconcile
	// semantics by settling UNKNOWN generically under the still-held lease.
	job, err := f.store.Get(context.Background(), sub.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Resolve(context.Background(), job, "ops-worker", jobs.Resolution{Kind: jobs.ResolutionUnknown}); err != nil {
		t.Fatal(err)
	}
	report, err = f.runOne(t)
	if err != nil || report.Outcome != "published" || report.Action != jobs.ActionReconcile {
		t.Fatalf("healed recovery did not publish (report=%+v err=%v)", report, err)
	}
	if f.calls != 1 {
		t.Fatalf("recovery re-dispatched (calls=%d)", f.calls)
	}
	// Corrupt the durable artifact: the read refuses, never serves bad bytes.
	out, err := f.svc.ReadPublished(context.Background(), f.workspace, sub.Resource.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := f.svc.latestAttempt(context.Background(), sub.Job.ID)
	if err != nil || rec == nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.artifactRoot, string(provider.KindScript), rec.ArtifactSHA256[:2], rec.ArtifactSHA256+".bin")
	if err := os.WriteFile(path, []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ReadPublished(context.Background(), f.workspace, sub.Resource.ID); !errors.Is(err, ErrUnpublished) {
		t.Fatal("corrupted artifact served")
	}
	_ = out
	// Tombstone after publication: the read refuses.
	if _, err := f.db.Exec(`UPDATE public.app_briefing_resources SET tombstoned_at=clock_timestamp() WHERE id=$1`, sub.Resource.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ReadPublished(context.Background(), f.workspace, sub.Resource.ID); !errors.Is(err, ErrUnpublished) {
		t.Fatal("tombstoned published resource served")
	}
}

// Fail-closed journal integrity: an internally inconsistent journal row refuses
// reconciliation, and a no-effect attestation contradicting a journaled artifact
// is ignored (stays UNKNOWN), never requeues for a fresh paid dispatch.
func TestJournalIntegrityAndContradictedAttestation(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	sub := f.submitScript(t)
	f.transport.fn = func(context.Context) (provider.RewriteResult, error) { return unknownResult() }
	if report, err := f.runOne(t); err != nil || report.Outcome != "unknown" {
		t.Fatalf("initial UNKNOWN failed: %v", err)
	}
	// Corrupt the journaled request bytes: the digest cross-check must refuse.
	if _, err := f.db.Exec(`UPDATE public.app_paid_attempts SET request_bytes=$2 WHERE job_id=$1`, sub.Job.ID, []byte(`{"tampered":true}`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := f.runOne(t); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("inconsistent journal row admitted: %v", err)
	}
	// Restore the bytes and bind a journaled artifact the store cannot verify.
	if _, err := f.db.Exec(`UPDATE public.app_paid_attempts SET request_bytes=$2, artifact_sha256=$3 WHERE job_id=$1`,
		sub.Job.ID, sub.RequestBytes, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	f.probe.attestNoEffect = true
	// The previous reconcile claim still holds its lease; expire it generically.
	job, err := f.store.Get(context.Background(), sub.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Resolve(context.Background(), job, "ops-worker", jobs.Resolution{Kind: jobs.ResolutionUnknown}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	report, err := f.runOne(t)
	if err != nil || report.Outcome != "unknown" || report.Action != jobs.ActionReconcile {
		t.Fatalf("contradicted attestation requeued (report=%+v err=%v)", report, err)
	}
	if f.calls != 1 {
		t.Fatalf("contradicted attestation led to paid calls (calls=%d)", f.calls)
	}
}

func TestInboxScopedPublication(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	ctx := context.Background()
	sub := f.submitScript(t)
	check := func(ws uuid.UUID, n int, audio bool) {
		t.Helper()
		items, err := f.svc.Inbox(ctx, ws)
		if err != nil || len(items) != n {
			t.Fatalf("inbox count %d want %d: %v", len(items), n, err)
		}
		if n > 0 && (items[0].ResourceID != sub.Resource.ID || (items[0].AudioPublishedAt != nil) != audio || (items[0].AudioSHA256 != "") != audio) {
			t.Fatal("incorrect publication metadata")
		}
	}
	check(f.workspace, 0, false)
	if _, err := f.runOne(t); err != nil {
		t.Fatal(err)
	}
	check(f.workspace, 1, false)
	check(uuid.New(), 0, false)
	f.submitAudio(t, sub.Resource.ID)
	if _, err := f.runOne(t); err != nil {
		t.Fatal(err)
	}
	check(f.workspace, 1, true)
	if _, err := f.db.Exec("UPDATE public.app_briefing_resources SET tombstoned_at=now() WHERE id=$1", sub.Resource.ID); err != nil {
		t.Fatal(err)
	}
	check(f.workspace, 0, false)
}
