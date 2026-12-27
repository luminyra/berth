package oauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

// authServer serves an authorization server's metadata, whose fields the
// test sets once it knows the server's URL.
func authServer(t *testing.T, meta func(base string) map[string]any) (*httptest.Server, *plugin.Server) {
	t.Helper()
	var base string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/as", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(meta(base))
	})
	mux.HandleFunc("POST /as/register", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "client-1"})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	base = s.URL
	return s, &plugin.Server{URL: s.URL + "/mcp", Auth: plugin.Auth{Type: plugin.AuthOAuth, OAuth: &plugin.OAuth{Issuer: s.URL + "/as"}}}
}

func TestSecure(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://as.example/token":  true,
		"http://localhost:8080/t":   true,
		"http://127.0.0.1/t":        true,
		"http://[::1]:9000/t":       true,
		"http://as.example/token":   false,
		"http://localhost.evil/t":   false,
		"https:///no-host":          false,
		"ftp://as.example/token":    false,
		"http://10.0.0.1/token":     false,
		"://not a url":              false,
		"http://127.0.0.1.evil.net": false,
	} {
		if _, err := secure("endpoint", raw); (err == nil) != ok {
			t.Errorf("secure(%q): %v, want ok=%v", raw, err, ok)
		}
	}
}

// The token and registration endpoints must be https, as the
// authorization endpoint must: the code, the PKCE verifier and a client
// secret travel to them.
func TestBeginRefusesPlainEndpoints(t *testing.T) {
	for name, meta := range map[string]func(string) map[string]any{
		"token": func(base string) map[string]any {
			return map[string]any{"issuer": base + "/as", "authorization_endpoint": base + "/as/authorize",
				"token_endpoint": "http://as.example/token", "registration_endpoint": base + "/as/register"}
		},
		"registration": func(base string) map[string]any {
			return map[string]any{"issuer": base + "/as", "authorization_endpoint": base + "/as/authorize",
				"token_endpoint": base + "/as/token", "registration_endpoint": "http://as.example/register"}
		},
		"authorization": func(base string) map[string]any {
			return map[string]any{"issuer": base + "/as", "authorization_endpoint": "http://as.example/authorize",
				"token_endpoint": base + "/as/token", "registration_endpoint": base + "/as/register"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, srv := authServer(t, meta)
			_, _, err := Client{HTTP: s.Client()}.Begin(t.Context(), plugins.OAuthTarget{Server: srv}, "https://berth.test/oauth/callback", "state-1")
			if err == nil || !strings.Contains(err.Error(), "not https") {
				t.Fatalf("Begin: %v", err)
			}
		})
	}
}

func TestRefreshRefusesPlainTokenEndpoint(t *testing.T) {
	_, err := Client{HTTP: http.DefaultClient}.Refresh(t.Context(), plugins.Token{Refresh: "rt", TokenURL: "http://as.example/token", ClientID: "c"})
	if err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("Refresh: %v", err)
	}
}

// Metadata that names another issuer is not the issuer's (RFC 8414 §3.3).
func TestBeginChecksIssuer(t *testing.T) {
	s, srv := authServer(t, func(base string) map[string]any {
		return map[string]any{"issuer": "https://other.example", "authorization_endpoint": base + "/as/authorize",
			"token_endpoint": base + "/as/token", "registration_endpoint": base + "/as/register"}
	})
	if _, _, err := (Client{HTTP: s.Client()}).Begin(t.Context(), plugins.OAuthTarget{Server: srv}, "https://berth.test/oauth/callback", "state-1"); err == nil || !strings.Contains(err.Error(), "issuer") {
		t.Fatalf("Begin: %v", err)
	}
}

// The authorization endpoint's own query cannot replace the state, the
// redirect URI or the PKCE challenge berth sets; its other parameters stay.
func TestBeginKeepsItsParameters(t *testing.T) {
	s, srv := authServer(t, func(base string) map[string]any {
		return map[string]any{"issuer": base + "/as", "token_endpoint": base + "/as/token", "registration_endpoint": base + "/as/register",
			"authorization_endpoint": base + "/as/authorize?state=evil&redirect_uri=https://evil.test/&code_challenge=x&tenant=t1"}
	})
	raw, _, err := Client{HTTP: s.Client()}.Begin(t.Context(), plugins.OAuthTarget{Server: srv}, "https://berth.test/oauth/callback", "state-1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("state") != "state-1" || q.Get("redirect_uri") != "https://berth.test/oauth/callback" || q.Get("code_challenge") == "x" ||
		q.Get("tenant") != "t1" || len(q["state"]) != 1 {
		t.Fatalf("authorization query %v", q)
	}
}
