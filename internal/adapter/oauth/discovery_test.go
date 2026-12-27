//go:build integration

package oauth

import (
	"net/http"
	"os"
	"testing"
	"time"
)

// This opt-in check reads only public metadata. It never calls an
// authorization or token endpoint, and it cannot mint a user token.
func TestPublicDiscovery(t *testing.T) {
	if os.Getenv("BERTH_TEST_PUBLIC_DISCOVERY") != "1" {
		t.Skip("set BERTH_TEST_PUBLIC_DISCOVERY=1 to read public provider metadata")
	}
	client := Client{HTTP: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
	for _, provider := range []struct {
		name, origin, issuer, authorize, token string
	}{
		{"Google", "https://accounts.google.com", "https://accounts.google.com",
			"https://accounts.google.com/o/oauth2/v2/auth", "https://oauth2.googleapis.com/token"},
		// The organizations document describes the endpoints but has a
		// template issuer. A real registration uses a concrete tenant ID.
		{"Entra", "https://login.microsoftonline.com/organizations/v2.0",
			"https://login.microsoftonline.com/{tenantid}/v2.0",
			"https://login.microsoftonline.com/organizations/oauth2/v2.0/authorize",
			"https://login.microsoftonline.com/organizations/oauth2/v2.0/token"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			m, err := client.metadata(t.Context(), provider.origin)
			if err != nil {
				t.Fatal(err)
			}
			if m.Issuer != provider.issuer || m.AuthorizationEndpoint != provider.authorize || m.TokenEndpoint != provider.token {
				t.Fatalf("unexpected public metadata: %+v", m)
			}
		})
	}
}
