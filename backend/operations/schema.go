package operations

import (
	"context"
	"database/sql"
)

// schema is the application-owned DDL for the three tables this module owns.
// It installs NO AMOS table, grant, role or authority: the jobs fragment and
// every native migration stay operator/AMOS-owned. The publication-bearing
// resource table replicates the native read-side owning-column contract.
var schema = []string{
	`CREATE TABLE IF NOT EXISTS public.app_briefing_resources (
	 id UUID PRIMARY KEY,
	 workspace_id UUID NOT NULL,
	 incarnation UUID NOT NULL,
	 version BIGINT NOT NULL CHECK (version >= 1),
	 tombstoned_at TIMESTAMPTZ,
	 published_at TIMESTAMPTZ,
	 title TEXT NOT NULL,
	 script_sha256 TEXT,
	 audio_sha256 TEXT,
	 audio_published_at TIMESTAMPTZ,
	 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
	 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
	)`,
	// Existing installations gain the audio lane columns idempotently.
	`ALTER TABLE public.app_briefing_resources ADD COLUMN IF NOT EXISTS audio_sha256 TEXT`,
	`ALTER TABLE public.app_briefing_resources ADD COLUMN IF NOT EXISTS audio_published_at TIMESTAMPTZ`,
	`CREATE TABLE IF NOT EXISTS public.app_paid_attempts (
	 seq BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	 attempt_id UUID NOT NULL UNIQUE,
	 job_id UUID NOT NULL,
	 installation_id UUID NOT NULL,
	 application_id UUID NOT NULL,
	 action TEXT NOT NULL CHECK (action IN ('execute','reconcile')),
	 fence_token BIGINT NOT NULL,
	 attempt INTEGER NOT NULL,
	 reconciliation_attempt INTEGER NOT NULL,
	 request_sha256 BYTEA NOT NULL CHECK (octet_length(request_sha256) = 32),
	 registration_sha256 BYTEA NOT NULL CHECK (octet_length(registration_sha256) = 32),
	 request_bytes BYTEA NOT NULL,
	 dispatch_deadline TIMESTAMPTZ NOT NULL,
	 admitted_at TIMESTAMPTZ NOT NULL,
	 outcome TEXT,
	 generation_id TEXT,
	 request_id TEXT,
	 artifact_sha256 TEXT,
	 charged_micro_usd BIGINT,
	 charge_basis TEXT,
	 observed_cost_usd TEXT,
	 settlement TEXT,
	 receipt JSONB,
	 committed_at TIMESTAMPTZ,
	 recorded_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
	 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
	)`,
	`CREATE INDEX IF NOT EXISTS app_paid_attempts_job_idx ON public.app_paid_attempts (job_id, seq DESC)`,
	`CREATE TABLE IF NOT EXISTS public.app_stage_checkpoints (
	 id UUID PRIMARY KEY,
	 job_id UUID NOT NULL,
	 fence_token BIGINT NOT NULL,
	 stage_id TEXT NOT NULL,
	 body JSONB NOT NULL,
	 sample_at TIMESTAMPTZ NOT NULL,
	 recorded_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
	)`,
}

// SchemaSQL returns copies of the module-owned DDL statements in apply order.
// It is operator tooling evidence (for example psql -f against the live
// database under the installation's owner custody); it grants no authority and
// performs no SQL. The host runtime never installs or repairs schema.
func SchemaSQL() []string {
	return append([]string(nil), schema...)
}

// ApplySchema installs the module-owned tables idempotently. Each statement is
// autocommitted by the caller's database handle; a failure refuses the whole
// composition before any job is submitted. It grants no runtime role or grant.
func ApplySchema(ctx context.Context, db *sql.DB) error {
	if db == nil || ctx == nil {
		return ErrInvalid
	}
	for _, statement := range schema {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
