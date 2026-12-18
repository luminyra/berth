//go:build integration

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/luminyra/dock"
)

// authServer is an MCP server behind OAuth 2.1: RFC 9728 metadata names
// its authorization server, which takes dynamic registration and PKCE,
// and the server answers only its access token.
type authServer struct {
	url string

	mu        sync.Mutex
	challenge string
	resource  string
	issued    int
}

func startAuthServer(t *testing.T) *authServer {
	a := &authServer{}
	mcp, err := dock.NewServer(dock.Options{Name: "mail", Version: "1", Identity: dock.Static(dock.Principal{Subject: "berth"})})
	if err != nil {
		t.Fatal(err)
	}
	if err := mcp.Add(dock.NewTool("inbox", dock.Spec{Description: "Counts mail.", Input: dock.Object()}, func(context.Context, struct{}) (*dock.Result, error) {
		return dock.TextResult("3 unread"), nil
	})); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-1" {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+a.url+`/.well-known/oauth-protected-resource/mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcp.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"resource": a.url + "/mcp", "authorization_servers": []string{a.url + "/as"}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/as", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": a.url + "/as", "authorization_endpoint": a.url + "/as/authorize", "token_endpoint": a.url + "/as/token",
			"registration_endpoint": a.url + "/as/register", "code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("POST /as/register", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "client-1"})
	})
	mux.HandleFunc("POST /as/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		a.mu.Lock()
		defer a.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "code-1" || r.Form.Get("client_id") != "client-1" || base64.RawURLEncoding.EncodeToString(sum[:]) != a.challenge ||
			r.Form.Get("resource") != a.resource {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		a.issued++
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "expires_in": 3600, "token_type": "Bearer"})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	a.url = s.URL
	return a
}

// A user signs in to a remote plugin with OAuth 2.1: berth discovers the
// authorization server, registers itself, sends the user there with PKCE,
// trades the code on the callback, keeps the tokens sealed, and the
// agent's calls carry the access token.
func TestOAuthSignIn(t *testing.T) {
	e := start(t)
	as := startAuthServer(t)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	agentToken := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})
	manifest, _ := json.Marshal(map[string]any{"name": "Mail", "version": "1.0.0", "url": as.url + "/mcp", "auth": map[string]any{"type": "oauth2"}})
	e.call("POST", "/v1/admin/plugins:addRemote", e.operator, map[string]any{"pluginId": "mail", "version": "1.0.0", "manifestJson": string(manifest), "approve": true}, 200, nil)
	var in install
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "mail", "scope": "SCOPE_USER"}, 200, &in)

	// Before the sign-in the agent sees no tool of it.
	if names := e.tools("/mcp", agentToken); strings.Contains(strings.Join(names, " "), "mail__") {
		t.Fatalf("tools before the sign-in: %v", names)
	}
	// A return URL the app did not list is refused.
	e.call("POST", "/v1/installs/"+in.ID+":authorize", userToken, map[string]any{"returnUrl": "https://evil.test/"}, 400, nil)
	var started struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}
	e.call("POST", "/v1/installs/"+in.ID+":authorize", userToken, map[string]any{"returnUrl": "https://app.test/plugins"}, 200, &started)
	u, err := url.Parse(started.AuthorizationURL)
	if err != nil || !strings.HasPrefix(started.AuthorizationURL, as.url+"/as/authorize?") {
		t.Fatalf("authorization URL %q", started.AuthorizationURL)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "client-1" || q.Get("resource") != as.url+"/mcp" ||
		q.Get("redirect_uri") != e.api+"/oauth/callback" || q.Get("state") == "" {
		t.Fatalf("authorization query %v", q)
	}
	as.mu.Lock()
	as.challenge, as.resource = q.Get("code_challenge"), q.Get("resource")
	as.mu.Unlock()

	// The authorization server sends the browser back with a code.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	callback := func(query string) *url.URL {
		res, err := noRedirect.Get(e.api + "/oauth/callback?" + query)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		loc, err := res.Location()
		if err != nil {
			t.Fatalf("callback: %d, no redirect", res.StatusCode)
		}
		return loc
	}
	loc := callback(url.Values{"state": {q.Get("state")}, "code": {"code-1"}}.Encode())
	if !strings.HasPrefix(loc.String(), "https://app.test/plugins?") || loc.Query().Get("berth_auth") != "ok" || loc.Query().Get("berth_install") != in.ID {
		t.Fatalf("callback went to %s", loc)
	}
	// The state is spent: the callback has nowhere to send the browser
	// back to, and says so.
	res, err := noRedirect.Get(e.api + "/oauth/callback?" + url.Values{"state": {q.Get("state")}, "code": {"code-1"}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("a spent state: %d", res.StatusCode)
	}

	if r := e.callTool("/mcp", agentToken, "mail__inbox", map[string]any{}); r.text() != "3 unread" {
		t.Fatalf("mail__inbox: %+v", r)
	}
	var list struct {
		Installs []struct {
			ID   string `json:"id"`
			Auth string `json:"auth"`
		} `json:"installs"`
	}
	e.call("GET", "/v1/installs", userToken, nil, 200, &list)
	if len(list.Installs) != 1 || list.Installs[0].Auth != "AUTH_STATE_SIGNED_IN" {
		t.Fatalf("installs %+v", list)
	}
}
