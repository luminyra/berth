package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

// contractTransport answers every request locally, including discovery.
// No request can escape to Google or Entra.
type contractTransport func(*http.Request) *http.Response

func (fn contractTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req), nil }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestCommercialContracts(t *testing.T) {
	const tenant = "11111111-2222-3333-4444-555555555555"
	const authority = "https://login.microsoftonline.com/" + tenant
	for _, fixture := range []struct {
		name, issuer, authorize, token string
		scopes                         []string
		offline                        bool
	}{
		{"Google", "https://accounts.google.com", "https://accounts.google.com/o/oauth2/v2/auth", "https://oauth2.googleapis.com/token", []string{"openid", "email"}, true},
		{"Entra", authority + "/v2.0", authority + "/oauth2/v2.0/authorize", authority + "/oauth2/v2.0/token", []string{"openid", "offline_access", "api://mail/access"}, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			r := Registration{App: "app", Plugin: "mail", Resource: "https://mail.example.invalid/mcp", Issuer: fixture.issuer,
				ClientID: "client", ClientSecret: "fixture-secret", TokenURL: fixture.token, Scopes: fixture.scopes,
				ScopeOnly: true, AccessTypeOffline: fixture.offline}
			target := plugins.OAuthTarget{App: r.App, Plugin: r.Plugin, Server: &plugin.Server{URL: r.Resource, Auth: plugin.Auth{Type: plugin.AuthOAuth,
				OAuth: &plugin.OAuth{Issuer: r.Issuer, ClientID: r.ClientID, Scopes: r.Scopes}}}}
			const callback = "https://berth.example.invalid/oauth/callback"
			var challenge string
			var calls int
			meta := serverMeta{Issuer: r.Issuer, AuthorizationEndpoint: fixture.authorize, TokenEndpoint: r.TokenURL, CodeChallengeMethods: []string{"S256"}}
			httpClient := &http.Client{Transport: contractTransport(func(req *http.Request) *http.Response {
				calls++
				switch req.URL.String() {
				case r.Issuer + "/.well-known/openid-configuration":
					body, err := json.Marshal(meta)
					if err != nil {
						t.Fatal(err)
					}
					return reply(http.StatusOK, string(body))
				case r.TokenURL:
					if err := req.ParseForm(); err != nil {
						t.Fatal(err)
					}
					form := req.PostForm
					if req.Method != http.MethodPost || form.Has("resource") || form.Get("client_id") != r.ClientID || req.Header.Get("Authorization") != "" {
						t.Fatal("unexpected token request")
					}
					switch form.Get("grant_type") {
					case "authorization_code":
						sum := sha256.Sum256([]byte(form.Get("code_verifier")))
						if base64.RawURLEncoding.EncodeToString(sum[:]) != challenge || form.Get("redirect_uri") != callback || form.Get("client_secret") != r.ClientSecret || form.Get("code") != "code" {
							t.Fatal("invalid exchange")
						}
						return reply(http.StatusOK, `{"access_token":"a","refresh_token":"refresh","expires_in":3600}`)
					case "refresh_token":
						if form.Get("client_secret") != "rotated" || form.Get("refresh_token") != "refresh" {
							t.Fatal("wrong renewal credentials")
						}
						return reply(http.StatusOK, `{"access_token":"b","expires_in":3600}`)
					}
				}
				if req.Method != http.MethodGet || !strings.Contains(req.URL.Path, "/.well-known/oauth-authorization-server") {
					t.Fatal("unexpected outbound request")
				}
				return reply(http.StatusNotFound, "")
			})}
			client := Client{HTTP: httpClient, Registrations: []Registration{r}}
			ctx := t.Context()
			start, flow, err := client.Begin(ctx, target, callback, "state")
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(start)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			challenge = q.Get("code_challenge")
			if !strings.HasPrefix(start, fixture.authorize+"?") || q.Has("resource") || q.Has("client_secret") || q.Get("state") != "state" ||
				q.Get("scope") != strings.Join(r.Scopes, " ") || q.Get("code_challenge_method") != "S256" || challenge == "" ||
				(q.Get("access_type") == "offline") != fixture.offline || flow.ClientSecret != "" {
				t.Fatal("incorrect authorization parameters")
			}
			tok, err := client.Exchange(ctx, flow, "code")
			if err != nil || tok.Access != "a" || tok.ClientSecret != "" {
				t.Fatalf("exchange: %v", err)
			}
			client.Registrations[0].ClientSecret = "rotated"
			next, err := client.Refresh(ctx, tok)
			if err != nil || next.Access != "b" || next.Refresh != tok.Refresh {
				t.Fatalf("refresh: %v", err)
			}
			bad := target
			bad.App = "another"
			n := calls
			if _, _, err := client.Begin(ctx, bad, callback, "state"); err == nil || calls != n {
				t.Fatal("client usable by another app")
			}
			bad = target
			bad.Plugin = "other"
			if _, _, err := client.Begin(ctx, bad, callback, "state"); err == nil || calls != n {
				t.Fatal("client usable by another plugin")
			}
			bad = target
			bad.Server = &plugin.Server{URL: "https://other.invalid", Auth: target.Server.Auth}
			if _, _, err := client.Begin(ctx, bad, callback, "state"); err == nil || calls != n {
				t.Fatal("client usable by another resource")
			}
			meta.TokenEndpoint = "https://other.invalid/token"
			if _, _, err := client.Begin(ctx, target, callback, "state"); err == nil {
				t.Fatal("untrusted token endpoint")
			}
			n = calls
			client.Registrations = nil
			if _, err := client.Refresh(ctx, next); err == nil || calls != n {
				t.Fatal("removed registration could renew")
			}
		})
	}
}

func TestTokenRedirectRefused(t *testing.T) {
	calls := 0
	client := Client{HTTP: &http.Client{Transport: contractTransport(func(*http.Request) *http.Response {
		calls++
		res := reply(http.StatusTemporaryRedirect, "")
		res.Header.Set("Location", "https://other.invalid/token")
		return res
	})}}
	if _, err := client.Refresh(t.Context(), plugins.Token{TokenURL: "https://issuer.invalid/token", Refresh: "fixture"}); err == nil || calls != 1 {
		t.Fatal("replayed a refresh grant across a redirect")
	}
}
