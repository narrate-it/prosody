package authhost

import (
	"encoding/json"
	"net/http"
	"regexp"

	"github.com/ajent-social/amos/apphost"
)

// AppleAssociation binds only the signed iOS app and its email callback.
// The operator supplies the application identifier prefix from the profile.
func AppleAssociation(prefix string) (apphost.ProductionRoute, error) {
	if !regexp.MustCompile("^[A-Z0-9]{10}$").MatchString(prefix) {
		return apphost.ProductionRoute{}, ErrConfiguration
	}
	apps := []string{prefix + ".run.sire.prosody"}
	body, err := json.Marshal(map[string]any{
		"webcredentials": map[string]any{"apps": apps},
		"applinks":       map[string]any{"details": []any{map[string]any{"appIDs": apps, "components": []any{map[string]any{"/": "/magic-link", "?": map[string]string{"app": "1"}}}}}},
	})
	if err != nil {
		return apphost.ProductionRoute{}, ErrConfiguration
	}
	return apphost.ProductionRoute{Method: http.MethodGet, Pattern: "/.well-known/apple-app-site-association", Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})}, nil
}
