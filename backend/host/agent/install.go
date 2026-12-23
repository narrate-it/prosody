package agent

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"strings"

	"github.com/ajent-social/amos/apphost"
	"github.com/ajent-social/amos/migrations"
)

//go:embed grants.sql
var grants string

// InstallSQL renders the immutable native ledger suffix and application grants.
// Run separately as the installation owner, never from the request path.
func InstallSQL() (string, error) {
	ms, err := apphost.ProductionMCPMigrations(20, []migrations.Migration{Migration()})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString(`BEGIN;
SET LOCAL search_path=public,pg_catalog;
SET LOCAL lock_timeout='5s';
SET LOCAL statement_timeout='30s';
LOCK TABLE public.amos_schema_migrations IN EXCLUSIVE MODE;
DO $$ BEGIN
 IF (SELECT count(*) FROM public.amos_schema_migrations)<>19
 OR (SELECT max(sequence) FROM public.amos_schema_migrations)<>19
 OR to_regclass('public.identity_email_enrollments') IS NULL
 OR to_regclass('public.identity_passkeys') IS NULL
 OR to_regclass('public.app_briefing_resources') IS NULL
 THEN RAISE EXCEPTION 'expected native combined19 with email enrollment and briefings'; END IF;
END $$;
`)
	for _, m := range ms {
		out.WriteString(m.SQL)
		fmt.Fprintf(&out, "\nINSERT INTO public.amos_schema_migrations(sequence,migration_id,checksum) VALUES (%d,'%s',decode('%x','hex'));\n", m.Sequence, m.ID(), sha256.Sum256([]byte(m.SQL)))
	}
	out.WriteString(grants)
	out.WriteString("\nCOMMIT;\n")
	return out.String(), nil
}
