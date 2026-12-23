package operations

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ajent-social/amos/app/operation"
	"github.com/ajent-social/amos/jobs"
	"github.com/google/uuid"
)

type agentTx struct {
	*sql.Tx
	f *opsFixture
}

func (t agentTx) QueryRowContext(ctx context.Context, q string, args ...any) operation.Row {
	return t.Tx.QueryRowContext(ctx, q, args...)
}
func (t agentTx) Enqueue(ctx context.Context, ordinal uint32, in jobs.Intent) (jobs.Job, error) {
	in.InstallationID = t.f.svc.install
	in.ApplicationID = t.f.svc.app
	in.Key = "operation:" + uuid.Must(uuid.NewV7()).String() + ":0"
	return t.f.store.EnqueueTx(ctx, t.Tx, in)
}

func TestAgentInbox(t *testing.T) {
	f := newOpsFixture(t, time.Minute)
	ctx := context.Background()
	schema, err := os.ReadFile("../host/agent/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{false, true} {
		tx, err := f.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		db := agentTx{tx, f}
		out, err := f.svc.enqueueAgent(ctx, db, db, f.workspace, "Summary", "Private source")
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if !commit {
			if err = tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if rep, err := f.runOne(t); err != nil || rep.Processed {
				t.Fatal("rolled-back job escaped")
			}
			continue
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		var payload string
		if err = f.db.QueryRow("SELECT payload::text FROM public.amos_jobs WHERE id=$1", out.Work).Scan(&payload); err != nil || strings.Contains(payload, "Private") || !strings.Contains(payload, out.Item.String()) {
			t.Fatal("job must contain only references", err)
		}
		for _, kind := range []string{KindScript, KindAudio} {
			report, err := f.runOne(t)
			if err != nil || report.Kind != kind || report.Outcome != "published" {
				t.Fatalf("%s: %s %v", kind, report.Outcome, err)
			}
		}
		items, err := f.svc.Inbox(ctx, f.workspace)
		if err != nil || len(items) != 1 || items[0].ResourceID != out.Item || items[0].AudioPublishedAt == nil || f.calls != 1 || f.audioCalls != 1 {
			t.Fatal("missing agent delivery", err)
		}
	}
}
