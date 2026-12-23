package agent

import (
	"github.com/ajent-social/amos/app/operation"
	"github.com/narrate-it/prosody/backend/operations"
	"strings"
	"testing"
)

func TestSubmissionOnly(t *testing.T) {
	cfg, err := Config(&operations.Service{})
	if err != nil {
		t.Fatal(err)
	}
	defs := cfg.Registry.Definitions()
	if len(defs) != 1 || defs[0].Metadata().OperationID != OperationID || !cfg.EnableCIMD || len(cfg.Permissions) != 1 || !strings.Contains(string(cfg.Mapping), "prosody_submit_text") {
		t.Fatal("missing closed CIMD catalog")
	}
	schema, err := operation.NewJSONSchema([]byte(InputSchema))
	if err != nil {
		t.Fatal(err)
	}
	inner, err := operation.NewJSONCodec[Input](schema)
	if err != nil {
		t.Fatal(err)
	}
	c := codec{inner}
	for _, body := range []string{`{"text":"hello","idempotencyKey":"1","workspace":"foreign"}`, `{"text":"hello","idempotencyKey":"1","model":"other"}`, `{"text":" ","idempotencyKey":"1"}`, `{"text":"hello","idempotencyKey":""}`, `{"text":"hello","idempotencyKey":"k","text":"again"}`} {
		if _, _, e := c.DecodeCanonical(operation.RawInput{Body: []byte(body)}); e == nil {
			t.Fatalf("accepted %s", body)
		}
	}
	if _, _, err = c.DecodeCanonical(operation.RawInput{Body: []byte(`{"idempotencyKey":"one","text":"Today's news"}`)}); err != nil {
		t.Fatal(err)
	}
}
