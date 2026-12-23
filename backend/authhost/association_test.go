package authhost

import (
	"net/http/httptest"
	"testing"
)

func TestAppleAssociation(t *testing.T) {
	if _, err := AppleAssociation("*"); err == nil {
		t.Fatal("wildcard prefix")
	}
	r, err := AppleAssociation("ABCDEFGHIJ")
	if err != nil || r.Method != "GET" || r.Pattern != "/.well-known/apple-app-site-association" || r.RequireSession {
		t.Fatal("invalid association route")
	}
	w := httptest.NewRecorder()
	r.Handler.ServeHTTP(w, httptest.NewRequest("GET", r.Pattern, nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != `{"applinks":{"details":[{"appIDs":["ABCDEFGHIJ.run.sire.prosody"],"components":[{"/":"/magic-link","?":{"app":"1"}}]}]},"webcredentials":{"apps":["ABCDEFGHIJ.run.sire.prosody"]}}` {
		t.Fatal("unexpected association")
	}
}
