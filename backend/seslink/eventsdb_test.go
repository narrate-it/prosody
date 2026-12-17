package seslink

import (
	"strings"
	"testing"

	"github.com/ajent-social/amos/storage"
)

// The journal connection must use the dedicated event role and never fall
// back to the issuer runtime role: the AMOS readiness boundary admits the
// runtime role only with zero privileges outside the public schema.
func TestEventsDatabaseSubstitutesDedicatedRole(t *testing.T) {
	base := storage.RuntimeConfig{
		Host: "db.example", Port: 5432, Database: "prosody",
		User: "prosody_runtime", Password: "runtime-secret",
		RootCAPEM: []byte("ca"), MaxOpenConns: 8,
	}
	got, err := EventsDatabase(base, map[string]string{
		"prosody_runtime": "runtime-secret",
		EventsRole:        "events-secret",
	})
	if err != nil {
		t.Fatalf("EventsDatabase: %v", err)
	}
	if got.User != EventsRole || got.Password != "events-secret" {
		t.Fatalf("journal connection must use the dedicated event role, got user=%q", got.User)
	}
	if got.Host != base.Host || got.Port != base.Port || got.Database != base.Database ||
		string(got.RootCAPEM) != string(base.RootCAPEM) || got.MaxOpenConns != base.MaxOpenConns {
		t.Fatal("EventsDatabase must preserve every non-credential connection field")
	}
	if base.User != "prosody_runtime" || base.Password != "runtime-secret" {
		t.Fatal("EventsDatabase must not mutate the issuer runtime configuration")
	}
}

func TestEventsDatabaseRefusesAbsentOrEmptyCredential(t *testing.T) {
	base := storage.RuntimeConfig{Host: "db.example", User: "prosody_runtime", Password: "runtime-secret"}
	for name, roles := range map[string]map[string]string{
		"absent": {"prosody_runtime": "runtime-secret"},
		"empty":  {EventsRole: ""},
		"nil":    nil,
	} {
		got, err := EventsDatabase(base, roles)
		if err == nil {
			t.Fatalf("%s: expected visible refusal, got user=%q", name, got.User)
		}
		if got.User != "" || got.Password != "" {
			t.Fatalf("%s: refusal must not return a usable configuration", name)
		}
		if !strings.Contains(err.Error(), EventsRole) {
			t.Fatalf("%s: refusal must name the missing role: %v", name, err)
		}
	}
}
