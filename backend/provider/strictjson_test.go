package provider

import "testing"

func TestStrictJSONAcceptsWellFormedDocuments(t *testing.T) {
	for _, doc := range []string{
		`{"a":"hello","b":[1,2,3]}`,
		`{"emoji":"😀"}`,
		`{"pair":"😀"}`,
		`{"literal":"\\ud800 text"}`,
		`{"esc":"quote\" and slash\\ and tab\t"}`,
		`[]`, `"plain"`, `null`, `123`,
	} {
		if err := validateStrictJSON([]byte(doc)); err != nil {
			t.Fatalf("expected acceptance of %q, got %v", doc, err)
		}
	}
}

func TestStrictJSONRefusesLossyUnicode(t *testing.T) {
	cases := map[string][]byte{
		"raw invalid utf8":  {'{', '"', 'a', '"', ':', '"', 0xff, '"', '}'},
		"lone high":         []byte(`{"a":"\ud800"}`),
		"lone low":          []byte(`{"a":"\udc00"}`),
		"high then high":    []byte(`{"a":"\ud800\ud800"}`),
		"high then plain":   []byte(`{"a":"\ud800x"}`),
		"high at end":       []byte(`{"a":"\ud800"}`),
		"high then lowcase": []byte(`{"a":"\ud800\udc0g"}`),
	}
	for name, doc := range cases {
		if err := validateStrictJSON(doc); err == nil {
			t.Fatalf("%s: expected refusal", name)
		}
	}
}

func TestStrictJSONRefusesMalformedStructure(t *testing.T) {
	for _, doc := range []string{`{"a":}`, `{`, `{"a":1,}`} {
		if err := validateStrictJSON([]byte(doc)); err == nil {
			t.Fatalf("expected refusal of %q", doc)
		}
	}
}
