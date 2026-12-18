package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ajent-social/amos/app"
	"github.com/ajent-social/amos/jobs/sqlstore"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/narrate-it/prosody/backend/operations"
	"github.com/narrate-it/prosody/backend/provider"
)

// Regression (delta review finding 1): the deployed worker drives RunOne under a
// cancel-only signal context. The borrowed-transaction compositions require a
// live future deadline (LockLeaseTx / txlifetime.Capture), so runOneIteration MUST
// wrap each claim in its own timeout or the worker is inert. This test drives the
// real host wrapper under a cancel-only parent against real PostgreSQL and
// asserts a submitted script job publishes; it also proves the bare cancel-only
// context is refused without the wrapper.

type hostStubTransport struct{}

func (hostStubTransport) Rewrite(context.Context, string, provider.RewriteRequest, provider.Admission) (provider.RewriteResult, error) {
	return provider.RewriteResult{
		Outcome: provider.Outcome{State: provider.ResponseReceived, GenerationID: "gen-host", RequestID: "req-host", PromptTokens: 10, CompletionTokens: 20},
		Text:    "host briefing", ChargedTokens: 30, ChargedMicroUSD: 5, ChargeBasis: provider.BasisActual,
	}, nil
}

func (hostStubTransport) Synthesize(context.Context, string, provider.SpeechRequest, provider.Admission) (provider.SpeechResult, error) {
	return provider.SpeechResult{
		Outcome: provider.Outcome{State: provider.ResponseReceived, GenerationID: "gen-host-audio"},
		Audio:   []byte("host-audio"), ContentType: "audio/mpeg", ChargedMicroUSD: 7, ChargeBasis: provider.BasisReserved,
	}, nil
}

func newHostOpsDB(t *testing.T) (*sql.DB, *sqlstore.Store) {
	t.Helper()
	value := os.Getenv("PROSODY_OPERATIONS_TEST_DATABASE_URL")
	if value == "" {
		t.Skip("PROSODY_OPERATIONS_TEST_DATABASE_URL not set: host worker regression needs a disposable PostgreSQL server (role with CREATEDB)")
	}
	adminConfig, err := pgx.ParseConfig(value)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	adminDB := stdlib.OpenDB(*adminConfig)
	if err := adminDB.PingContext(ctx); err != nil {
		_ = adminDB.Close()
		t.Fatal(err)
	}
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		_ = adminDB.Close()
		t.Fatal(err)
	}
	name := "prosody_host_" + hex.EncodeToString(suffix[:])
	if _, err := adminDB.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		_ = adminDB.Close()
		t.Fatal(err)
	}
	testConfig := adminConfig.Copy()
	testConfig.Database = name
	db := stdlib.OpenDB(*testConfig)
	t.Cleanup(func() {
		_ = db.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		if _, err := adminDB.ExecContext(dropCtx, "DROP DATABASE IF EXISTS "+name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
		_ = adminDB.Close()
	})
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/ajent-social/amos").Output()
	if err != nil {
		t.Fatal(err)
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
			t.Fatal(err)
		}
	}
	if err := operations.ApplySchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	store, err := sqlstore.New(db, sqlstore.Config{
		ClaimKinds:                []string{operations.KindScript, operations.KindAudio, operations.KindPlan},
		MaxPayloadBytes:           1 << 20,
		MaxAttempts:               3,
		MaxReconciliationAttempts: 4,
		MaxLease:                  5 * time.Minute,
		MaxRetryDelay:             time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return db, store
}

// Regression (deployment-discovered): AMOS reserves the /api root (and others),
// so business routes under /api are rejected by NewProduction. The operations
// routes must register against the real AMOS router. This catches a reserved or
// conflicting pattern without a full native fixture.
func TestOperationsRoutesRegisterAgainstAMOSRouter(t *testing.T) {
	application, err := app.New(app.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rt := &operationsRuntime{}
	routes := rt.routes()
	if len(routes) != 5 {
		t.Fatalf("expected 5 operations routes, got %d", len(routes))
	}
	for _, route := range routes {
		if !route.RequireSession {
			t.Fatalf("route %s %s is not session-protected", route.Method, route.Pattern)
		}
		if err := application.RegisterBusinessRoute(route.Method, route.Pattern, route.Handler); err != nil {
			t.Fatalf("route %s %s rejected by the AMOS router: %v", route.Method, route.Pattern, err)
		}
	}
}

// Regression (deployment-discovered): AMOS native readiness pins the issuer
// runtime role's grant inventory exactly, so operations must use a DEDICATED
// role. openOperations refuses an operationsRole equal to the runtime role
// before touching storage.
func TestOpenOperationsRefusesRuntimeRole(t *testing.T) {
	inst := installation{RuntimeRole: "prosody_runtime"}
	inst.Scope.InstallationID = uuid.Must(uuid.NewV7()).String()
	inst.Scope.ApplicationID = uuid.Must(uuid.NewV7()).String()
	inst.Scope.EnvironmentID = uuid.Must(uuid.NewV7()).String()
	roles := rolesFile{Roles: map[string]string{"prosody_runtime": "x"}, Host: "localhost", Port: 5432}
	cfg := &opsConfig{OperationsRole: "prosody_runtime", BudgetTokens: 1, BudgetCostMicroUSD: 1, NativeRole: "n", AppRole: "a", WorkerOwner: "w", OpenRouterKeyFile: "/k", ArtifactsDir: t.TempDir()}
	// Assert the SPECIFIC guard refusal (not a later CA/storage error), so removing
	// the role guard is actually caught even though ca is nil here.
	_, err := openOperations(inst, roles, nil, cfg)
	if err == nil || !strings.Contains(err.Error(), "must differ from the issuer runtime role") {
		t.Fatalf("expected the runtime-role guard refusal, got %v", err)
	}
	// The owner/app role is also refused (defense in depth: least privilege).
	cfg.OperationsRole = "a"
	if _, err := openOperations(inst, roles, nil, cfg); err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("expected the app-role guard refusal, got %v", err)
	}
	// A dedicated role with no custody password is refused (before storage).
	cfg.OperationsRole = "prosody_operations"
	if _, err := openOperations(inst, roles, nil, cfg); err == nil || !strings.Contains(err.Error(), "no custody password") {
		t.Fatalf("expected the missing-password refusal, got %v", err)
	}
}

func TestHostWorkerProcessesUnderCancelOnlyContext(t *testing.T) {
	db, store := newHostOpsDB(t)
	artifacts, err := provider.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := operations.NewPlan(operations.PlanSpec{NativeRole: "native_role", AppRole: "app_role", ContinuationDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := operations.New(operations.Config{
		DB: db, Store: store, Plan: plan, Transport: hostStubTransport{}, Speech: hostStubTransport{},
		KeySource: func(context.Context) (string, error) { return "test-key", nil },
		Artifacts: artifacts, InstallationID: uuid.Must(uuid.NewV7()), ApplicationID: uuid.Must(uuid.NewV7()),
		Owner: "host-ops-worker", Lease: 180 * time.Second, RetryAfter: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	rt := &operationsRuntime{svc: svc, db: db, lease: 180 * time.Second, poll: time.Millisecond}
	workspace := uuid.Must(uuid.NewV7())
	submit := func(title string) operations.Submission {
		sub, err := svc.SubmitScript(context.Background(), operations.ScriptRequest{
			Workspace: workspace, Title: title, Model: "m", Source: "source",
			MaxTokens: 64, PromptTokens: 16, Deadline: time.Now().UTC().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	control := submit("control")
	worker := submit("worker")
	// The parent is cancel-only (like signal.NotifyContext): no deadline.
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Premise: a bare cancel-only context claims (leases) the control job, then
	// LockLeaseTx refuses it for lack of a deadline. This consumes the control job.
	if _, err := svc.RunOne(parent); !errors.Is(err, sqlstore.ErrInvalidConfig) {
		t.Fatalf("bare cancel-only context was not refused by LockLeaseTx (err=%v); the regression premise changed", err)
	}
	// The control job was claimed but never settled: its resource stays unpublished.
	if _, err := svc.ReadPublished(parent, workspace, control.Resource.ID); !errors.Is(err, operations.ErrUnpublished) {
		t.Fatalf("control job published despite the deadline-less refusal: %v", err)
	}
	// The host wrapper supplies the per-iteration deadline and publishes the
	// next queued job (the control job is now leased and not re-claimable).
	report, err := rt.runOneIteration(parent)
	if err != nil || !report.Processed || report.Outcome != "published" || report.Receipt == nil {
		t.Fatalf("host worker did not publish under cancel-only parent: report=%+v err=%v", report, err)
	}
	if report.JobID != worker.Job.ID {
		t.Fatalf("host worker processed the wrong job: %s != %s", report.JobID, worker.Job.ID)
	}
	if _, err := svc.ReadPublished(parent, workspace, worker.Resource.ID); err != nil {
		t.Fatalf("published read after host worker iteration: %v", err)
	}
}
