// Application operations composition for the Prosody host: the submit ->
// generate -> listen paid lanes (backend/operations) mounted as session-protected
// business routes beside the native account/issuer graph, driven by ONE
// application sole-worker loop. This is application-owned composition only: it
// installs no schema, grants no native authority, adds no second scheduler (the
// AMOS host worker claims only delivery.Kind; this worker claims only the
// prosody.briefing.* lanes via ClaimKinds), and never embeds the provider key.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ajent-social/amos/apphost"
	"github.com/ajent-social/amos/identity"
	"github.com/ajent-social/amos/jobs/sqlstore"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/narrate-it/prosody/backend/operations"
	"github.com/narrate-it/prosody/backend/provider"
)

// opsConfig is operator-supplied operations configuration read from custody
// (ops.json). It is never embedded in the binary. Absent ops.json disables the
// operations composition visibly and the host serves the account graph only.
type opsConfig struct {
	BudgetTokens              int64  `json:"budgetTokens"`
	BudgetCostMicroUSD        int64  `json:"budgetCostMicroUSD"`
	PollIntervalMilliseconds  int    `json:"pollIntervalMilliseconds"`
	LeaseSeconds              int    `json:"leaseSeconds"`
	ContinuationDelayMillis   int    `json:"continuationDelayMilliseconds"`
	NativeRole                string `json:"nativeRole"`
	AppRole                   string `json:"appRole"`
	OperationsRole            string `json:"operationsRole"`
	WorkerOwner               string `json:"workerOwner"`
	OpenRouterKeyFile         string `json:"openRouterKeyFile"`
	ArtifactsDir              string `json:"artifactsDir"`
	MaxAttempts               int    `json:"maxAttempts"`
	MaxReconciliationAttempts int    `json:"maxReconciliationAttempts"`
}

type operationsRuntime struct {
	svc     *operations.Service
	db      *sql.DB
	install uuid.UUID
	app     uuid.UUID
	env     uuid.UUID
	poll    time.Duration
	lease   time.Duration
}

// loadOpsConfig reads ops.json from custody. A missing file returns (nil, nil):
// operations are disabled, account host only. A present-but-invalid file is a
// visible refusal (the host must not silently degrade a configured pipeline).
func loadOpsConfig(root string) (*opsConfig, error) {
	data, err := os.ReadFile(root + "/ops.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg opsConfig
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("ops.json: %w", err)
	}
	if dec.More() {
		return nil, errors.New("ops.json: trailing data after the configuration document")
	}
	if cfg.BudgetTokens <= 0 || cfg.BudgetCostMicroUSD <= 0 || cfg.NativeRole == "" || cfg.AppRole == "" ||
		cfg.OperationsRole == "" || cfg.WorkerOwner == "" || cfg.OpenRouterKeyFile == "" || cfg.ArtifactsDir == "" {
		return nil, errors.New("ops.json: budget, roles, owner, key file and artifacts dir are required")
	}
	if cfg.PollIntervalMilliseconds <= 0 {
		cfg.PollIntervalMilliseconds = 500
	}
	if cfg.LeaseSeconds <= 0 {
		cfg.LeaseSeconds = 180
	}
	// The store's MaxLease is 5 minutes; a larger configured lease would make
	// every Claim fail ErrInvalidConfig at runtime (a stalled pipeline). Refuse
	// at startup instead.
	if cfg.LeaseSeconds > 300 {
		return nil, errors.New("ops.json: leaseSeconds must not exceed the 300s store MaxLease")
	}
	if cfg.ContinuationDelayMillis <= 0 {
		cfg.ContinuationDelayMillis = 1000
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.MaxReconciliationAttempts <= 0 {
		cfg.MaxReconciliationAttempts = 4
	}
	return &cfg, nil
}

// openOperations binds the application operations composition to a dedicated
// operations-role pool (verified TLS), the budgeted BYOK provider, the durable
// artifact store and the sole-worker service. It installs no schema and grants
// no authority; the operator applies the app schema and grants separately.
func openOperations(inst installation, roles rolesFile, ca []byte, cfg *opsConfig) (*operationsRuntime, error) {
	// Operations use a DEDICATED database role, never the issuer runtime role:
	// AMOS native readiness pins the runtime role's grant inventory exactly, so
	// app-table grants on it would refuse host startup. The operations role holds
	// only the app lanes' queue/app-table grants plus SELECT for workspace scoping.
	// The owner/app role is also refused (least privilege: it needs no app grants).
	if cfg.OperationsRole == inst.RuntimeRole {
		return nil, errors.New("operations: operationsRole must differ from the issuer runtime role")
	}
	if cfg.OperationsRole == cfg.AppRole {
		return nil, errors.New("operations: operationsRole must differ from the owner/app role")
	}
	password, ok := roles.Roles[cfg.OperationsRole]
	if !ok || password == "" {
		return nil, fmt.Errorf("operations: no custody password for role %q", cfg.OperationsRole)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("operations: database CA not admitted")
	}
	cc, err := pgx.ParseConfig(fmt.Sprintf("postgres://%s@%s:%d/%s", cfg.OperationsRole, roles.Host, roles.Port, inst.Database))
	if err != nil {
		return nil, err
	}
	cc.Password = password
	cc.TLSConfig = &tls.Config{RootCAs: pool, ServerName: roles.Host, MinVersion: tls.VersionTLS12}
	db := stdlib.OpenDB(*cc)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)

	store, err := sqlstore.New(db, sqlstore.Config{
		// Claim ONLY the application lanes; the AMOS host worker owns delivery.Kind.
		// ClaimScopes is deliberately empty: it filters on billing-endpoint fields
		// embedded in job payloads, which these app lanes do not carry. Kind-only
		// claiming is correct for this single-installation host; the principal
		// install/app/env check on every route fences foreign callers.
		ClaimKinds: []string{operations.KindScript, operations.KindAudio, operations.KindPlan},
		// Cover the documented intake maxima: a script canonical request carries
		// source (<=200KB) + instructions (<=16KB) base64-expanded (~288KB); audio
		// carries script text (<=64KB) base64-expanded (~85KB). 1MiB is the store
		// hard max and admits both with headroom (intake also caps sizes).
		MaxPayloadBytes:           1 << 20,
		MaxAttempts:               cfg.MaxAttempts,
		MaxReconciliationAttempts: cfg.MaxReconciliationAttempts,
		MaxLease:                  5 * time.Minute,
		MaxRetryDelay:             time.Minute,
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	client := provider.New()
	ledger, err := provider.NewLedger(cfg.BudgetTokens, cfg.BudgetCostMicroUSD)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	prov := provider.NewProvider(client, ledger)
	artifacts, err := provider.OpenStore(cfg.ArtifactsDir)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	plan, err := operations.NewPlan(operations.PlanSpec{
		NativeRole: cfg.NativeRole, AppRole: cfg.AppRole,
		ContinuationDelay: time.Duration(cfg.ContinuationDelayMillis) * time.Millisecond,
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	probe, err := operations.NewGenerationCostProbe(client)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	keyFile := cfg.OpenRouterKeyFile
	keySource := func(context.Context) (string, error) {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			return "", err
		}
		key := strings.TrimSpace(string(b))
		if key == "" {
			return "", errors.New("provider key file empty")
		}
		return key, nil
	}
	svc, err := operations.New(operations.Config{
		DB: db, Store: store, Plan: plan, Transport: prov, Speech: prov,
		KeySource: keySource, Artifacts: artifacts, Probe: probe,
		InstallationID: uuid.MustParse(inst.Scope.InstallationID),
		ApplicationID:  uuid.MustParse(inst.Scope.ApplicationID),
		Owner:          cfg.WorkerOwner,
		Lease:          time.Duration(cfg.LeaseSeconds) * time.Second,
		RetryAfter:     time.Second,
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &operationsRuntime{
		svc: svc, db: db,
		install: uuid.MustParse(inst.Scope.InstallationID),
		app:     uuid.MustParse(inst.Scope.ApplicationID),
		env:     uuid.MustParse(inst.Scope.EnvironmentID),
		poll:    time.Duration(cfg.PollIntervalMilliseconds) * time.Millisecond,
		lease:   time.Duration(cfg.LeaseSeconds) * time.Second,
	}, nil
}

// personalWorkspace resolves the caller's active personal workspace with a
// plain SELECT (the operations role holds SELECT on workspaces/identity_persons).
// This is application-owned scoping for app_briefing_resources, NOT a native
// current-workspace authority assertion: the native session middleware already
// authenticated the principal, and the app owns the meaning of workspace_id.
func (rt *operationsRuntime) personalWorkspace(ctx context.Context, p identity.Principal) (uuid.UUID, error) {
	var id uuid.UUID
	err := rt.db.QueryRowContext(ctx, `SELECT w.id FROM public.workspaces w
	 JOIN public.identity_persons p ON p.id=w.personal_owner_id AND p.installation_id=w.installation_id AND p.application_id=w.application_id
	 WHERE w.installation_id=$1 AND w.application_id=$2 AND w.personal_owner_id=$3 AND w.kind='personal' AND w.state='active' AND p.state='active'`,
		rt.install, rt.app, p.PersonID()).Scan(&id)
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func (rt *operationsRuntime) principal(w http.ResponseWriter, r *http.Request) (identity.Principal, bool) {
	p, ok := apphost.NativePrincipalFromContext(r.Context())
	if !ok || p.InstallationID() != rt.install || p.ApplicationID() != rt.app || p.EnvironmentID() != rt.env || p.PersonID() == uuid.Nil {
		writeOpsError(w, http.StatusForbidden, "request.principal_denied")
		return identity.Principal{}, false
	}
	return p, true
}

func writeOpsError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func writeOpsJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// routes mounts the finite session-protected application operations surface.
// The prefix is /briefings, NOT /api: AMOS reserves /api (and /oauth, /account,
// /workspaces, /billing, /mcp, ...); a reserved root is rejected by
// NewProduction. TestOperationsRoutesRegisterAgainstAMOSRouter guards this.
func (rt *operationsRuntime) routes() []apphost.ProductionRoute {
	return []apphost.ProductionRoute{
		{Method: http.MethodGet, Pattern: "/briefings/session", RequireSession: true, Handler: http.HandlerFunc(rt.handleSession)},
		{Method: http.MethodPost, Pattern: "/briefings/submit", RequireSession: true, Handler: http.HandlerFunc(rt.handleSubmit)},
		{Method: http.MethodGet, Pattern: "/briefings/inbox", RequireSession: true, Handler: http.HandlerFunc(rt.handleInbox)},
		{Method: http.MethodGet, Pattern: "/briefings/published", RequireSession: true, Handler: http.HandlerFunc(rt.handlePublished)},
		{Method: http.MethodPost, Pattern: "/briefings/audio/submit", RequireSession: true, Handler: http.HandlerFunc(rt.handleAudioSubmit)},
		{Method: http.MethodGet, Pattern: "/briefings/audio/published", RequireSession: true, Handler: http.HandlerFunc(rt.handleAudioPublished)},
	}
}

func (rt *operationsRuntime) handleSession(w http.ResponseWriter, r *http.Request) {
	p, ok := rt.principal(w, r)
	if !ok {
		return
	}
	token, ok := apphost.CSRFTokenFromContext(r.Context())
	if !ok {
		writeOpsError(w, http.StatusServiceUnavailable, "request.csrf_unavailable")
		return
	}
	ws, err := rt.personalWorkspace(r.Context(), p)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "workspace.unavailable")
		return
	}
	writeOpsJSON(w, http.StatusOK, map[string]string{
		"csrf": token, "workspace_id": ws.String(), "person_id": p.PersonID().String(),
	})
}

// submitBody is the bounded script intake. Prices are explicit current catalog
// figures (integer micro-USD per million tokens); there is no guessed price.
type submitBody struct {
	Title                             string     `json:"title"`
	Source                            string     `json:"source"`
	Instructions                      string     `json:"instructions"`
	Model                             string     `json:"model"`
	MaxTokens                         int        `json:"max_tokens"`
	PromptTokens                      int        `json:"prompt_tokens"`
	PromptPriceMicroUSDPerMillion     int64      `json:"prompt_price_micro_usd_per_million"`
	CompletionPriceMicroUSDPerMillion int64      `json:"completion_price_micro_usd_per_million"`
	Audio                             *audioBody `json:"audio,omitempty"`
}

type audioBody struct {
	Model                             string `json:"model"`
	Voice                             string `json:"voice"`
	PromptTokens                      int    `json:"prompt_tokens"`
	MaxCompletionTokens               int    `json:"max_completion_tokens"`
	PromptPriceMicroUSDPerMillion     int64  `json:"prompt_price_micro_usd_per_million"`
	CompletionPriceMicroUSDPerMillion int64  `json:"completion_price_micro_usd_per_million"`
}

func readOpsBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeOpsError(w, http.StatusBadRequest, "request.invalid_body")
		return false
	}
	return true
}

func (rt *operationsRuntime) handleSubmit(w http.ResponseWriter, r *http.Request) {
	p, ok := rt.principal(w, r)
	if !ok {
		return
	}
	var body submitBody
	if !readOpsBody(w, r, &body) {
		return
	}
	ws, err := rt.personalWorkspace(r.Context(), p)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "workspace.unavailable")
		return
	}
	req := operations.ScriptRequest{
		Workspace: ws, Title: body.Title, Model: body.Model, Instructions: body.Instructions, Source: body.Source,
		MaxTokens: body.MaxTokens, PromptTokens: body.PromptTokens,
		Price:    provider.Price{PromptMicroUSDPerMillion: body.PromptPriceMicroUSDPerMillion, CompletionMicroUSDPerMillion: body.CompletionPriceMicroUSDPerMillion},
		Deadline: time.Now().UTC().Add(30 * time.Minute),
	}
	if body.Audio != nil {
		req.Audio = &operations.AudioIntent{
			Model: body.Audio.Model, Voice: body.Audio.Voice,
			PromptTokens: body.Audio.PromptTokens, MaxCompletionTokens: body.Audio.MaxCompletionTokens,
			PromptPriceMicroUSDPerMillion: body.Audio.PromptPriceMicroUSDPerMillion, CompletionPriceMicroUSDPerMillion: body.Audio.CompletionPriceMicroUSDPerMillion,
		}
	}
	sub, err := rt.svc.SubmitScript(r.Context(), req)
	if err != nil {
		writeOpsError(w, http.StatusBadRequest, "submit.refused")
		return
	}
	writeOpsJSON(w, http.StatusAccepted, map[string]string{
		"resource_id": sub.Resource.ID.String(), "job_id": sub.Job.ID.String(), "workspace_id": ws.String(),
	})
}

func (rt *operationsRuntime) resourceQuery(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.URL.Query().Get("resource"))
	if err != nil || id == uuid.Nil {
		writeOpsError(w, http.StatusBadRequest, "request.invalid_resource")
		return uuid.Nil, false
	}
	return id, true
}

func (rt *operationsRuntime) handlePublished(w http.ResponseWriter, r *http.Request) {
	p, ok := rt.principal(w, r)
	if !ok {
		return
	}
	resource, ok := rt.resourceQuery(w, r)
	if !ok {
		return
	}
	ws, err := rt.personalWorkspace(r.Context(), p)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "workspace.unavailable")
		return
	}
	out, err := rt.svc.ReadPublished(r.Context(), ws, resource)
	if err != nil {
		writeOpsError(w, http.StatusNotFound, "briefing.unpublished")
		return
	}
	writeOpsJSON(w, http.StatusOK, map[string]any{
		"resource_id": out.ResourceID.String(), "title": out.Title, "script": string(out.Script),
		"published_at": out.PublishedAt.Format(time.RFC3339Nano), "version": out.Version,
		"manifest": out.Manifest,
	})
}

func (rt *operationsRuntime) handleAudioSubmit(w http.ResponseWriter, r *http.Request) {
	p, ok := rt.principal(w, r)
	if !ok {
		return
	}
	var body struct {
		ResourceID                        string `json:"resource_id"`
		Model                             string `json:"model"`
		Voice                             string `json:"voice"`
		PromptTokens                      int    `json:"prompt_tokens"`
		MaxCompletionTokens               int    `json:"max_completion_tokens"`
		PromptPriceMicroUSDPerMillion     int64  `json:"prompt_price_micro_usd_per_million"`
		CompletionPriceMicroUSDPerMillion int64  `json:"completion_price_micro_usd_per_million"`
	}
	if !readOpsBody(w, r, &body) {
		return
	}
	resource, err := uuid.Parse(body.ResourceID)
	if err != nil || resource == uuid.Nil {
		writeOpsError(w, http.StatusBadRequest, "request.invalid_resource")
		return
	}
	ws, err := rt.personalWorkspace(r.Context(), p)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "workspace.unavailable")
		return
	}
	sub, err := rt.svc.SubmitAudio(r.Context(), operations.AudioRequest{
		Workspace: ws, ResourceID: resource, Model: body.Model, Voice: body.Voice,
		PromptTokens: body.PromptTokens, MaxCompletionTokens: body.MaxCompletionTokens,
		Price:    provider.Price{PromptMicroUSDPerMillion: body.PromptPriceMicroUSDPerMillion, CompletionMicroUSDPerMillion: body.CompletionPriceMicroUSDPerMillion},
		Deadline: time.Now().UTC().Add(30 * time.Minute),
	})
	if err != nil {
		writeOpsError(w, http.StatusBadRequest, "audio.submit_refused")
		return
	}
	writeOpsJSON(w, http.StatusAccepted, map[string]string{"job_id": sub.Job.ID.String(), "resource_id": resource.String()})
}

func (rt *operationsRuntime) handleAudioPublished(w http.ResponseWriter, r *http.Request) {
	p, ok := rt.principal(w, r)
	if !ok {
		return
	}
	resource, ok := rt.resourceQuery(w, r)
	if !ok {
		return
	}
	ws, err := rt.personalWorkspace(r.Context(), p)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "workspace.unavailable")
		return
	}
	out, err := rt.svc.ReadPublishedAudio(r.Context(), ws, resource)
	if err != nil {
		writeOpsError(w, http.StatusNotFound, "audio.unpublished")
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Artifact-SHA256", out.Manifest.SHA256)
	w.Header().Set("X-Published-At", out.PublishedAt.Format(time.RFC3339Nano))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(out.Audio)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(out.Audio)
	}
}

// runWorker is the ONE application sole-worker loop. It claims at most one job
// per RunOne call (the service owns no loop); this caller drives repetition and
// idles politely when the queue is empty. It is not a second scheduler: the
// AMOS host worker claims only delivery.Kind, this loop only prosody.briefing.*.
func (rt *operationsRuntime) runWorker(ctx context.Context) {
	for ctx.Err() == nil {
		report, err := rt.runOneIteration(ctx)
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "host: operations worker:", err)
		}
		if report.Processed && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(rt.poll):
		}
	}
}

// runOneIteration drives ONE RunOne claim under a deadline-bearing context
// bounded by the lease. The borrowed-transaction compositions require a live
// future deadline (AMOS txlifetime.Capture / LockLeaseTx refuse a deadline-less
// context with ErrInvalidConfig); the parent signal context is cancel-only, so
// each iteration MUST supply its own timeout or the worker is inert. The timeout
// equals the lease so a claim cannot outlive its own lease; the budgeted
// provider transport (<=120s) fits within the default 180s lease.
func (rt *operationsRuntime) runOneIteration(ctx context.Context) (operations.Report, error) {
	step, cancel := context.WithTimeout(ctx, rt.lease)
	defer cancel()
	return rt.svc.RunOne(step)
}

func (rt *operationsRuntime) handleInbox(w http.ResponseWriter, r *http.Request) {
	p, ok := rt.principal(w, r)
	if !ok {
		return
	}
	ws, err := rt.personalWorkspace(r.Context(), p)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "workspace.unavailable")
		return
	}
	items, err := rt.svc.Inbox(r.Context(), ws)
	if err != nil {
		writeOpsError(w, http.StatusServiceUnavailable, "inbox.unavailable")
		return
	}
	writeOpsJSON(w, http.StatusOK, map[string]any{"workspace_id": ws, "person_id": p.PersonID(), "items": items})
}
