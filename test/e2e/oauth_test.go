//go:build integration

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
//
// Like an OAuth 2.1 server for public clients, it rotates the refresh
// token on each use, and revokes the whole sign-in when a spent one comes
// back.
type authServer struct {
	url string
	// expiresIn is the lifetime of the access tokens it issues.
	expiresIn int

	mu        sync.Mutex
	challenge string
	resource  string
	issued    int
	refreshed int
	refresh   string
	valid     map[string]bool
	revoked   bool
}

func startAuthServer(t *testing.T, expiresIn int) *authServer {
	a := &authServer{expiresIn: expiresIn, valid: map[string]bool{}}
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
		a.mu.Lock()
		ok := !a.revoked && a.valid[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		a.mu.Unlock()
		if !ok {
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
		if r.Form.Get("grant_type") == "refresh_token" {
			if a.revoked || r.Form.Get("refresh_token") != a.refresh || r.Form.Get("client_id") != "client-1" {
				a.revoked = true
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			a.refreshed++
			access := fmt.Sprintf("at-%d", a.refreshed+1)
			a.refresh, a.valid[access] = fmt.Sprintf("rt-%d", a.refreshed+1), true
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": a.refresh, "expires_in": a.expiresIn, "token_type": "Bearer"})
			return
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "code-1" || r.Form.Get("client_id") != "client-1" || base64.RawURLEncoding.EncodeToString(sum[:]) != a.challenge ||
			r.Form.Get("resource") != a.resource {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		a.issued++
		a.refresh, a.valid["at-1"] = "rt-1", true
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "expires_in": a.expiresIn, "token_type": "Bearer"})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	a.url = s.URL
	return a
}

// A user signs in to a remote plugin with OAuth 2.1: berth discovers the
// authorization server, registers itself, sends the user there with PKCE,
// trades the code once the app returns it as that user, keeps the tokens sealed, and the
// agent's calls carry the access token.
func TestOAuthSignIn(t *testing.T) {
	e := start(t)
	as := startAuthServer(t, 3600)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	agentToken := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})
	manifest := mustJSON(t, map[string]any{"name": "Mail", "version": "1.0.0", "url": as.url + "/mcp", "auth": map[string]any{"type": "oauth2"}})
	e.call("POST", "/v1/admin/plugins:addRemote", e.operator, map[string]any{"pluginId": "mail", "version": "1.0.0", "manifestJson": string(manifest), "approve": true}, 200, nil)
	var in install
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "mail", "scope": "SCOPE_USER"}, 200, &in)

	// Before the sign-in the agent sees no tool of it.
	if names := e.tools("/mcp", agentToken); strings.Contains(strings.Join(names, " "), "mail__") {
		t.Fatalf("tools before the sign-in: %v", names)
	}
	// No return URL and one the app did not list are refused, as are those that
	// only begin with the text of one it did.
	for _, evil := range []string{"", "https://evil.test/", "https://app.test.evil.test/", "https://app.test@evil.test/"} {
		e.call("POST", "/v1/installs/"+in.ID+":authorize", userToken, map[string]any{"returnUrl": evil}, 400, nil)
	}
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
	status, loc := callback(t, e, q.Get("state"))
	if status != http.StatusFound || loc == nil {
		t.Fatalf("callback: %d, no redirect", status)
	}
	if !strings.HasPrefix(loc.String(), "https://app.test/plugins?") || loc.Query().Get("berth_auth") != "confirm" || loc.Query().Get("berth_install") != in.ID {
		t.Fatalf("callback went to %s", loc)
	}
	// Someone else who consented cannot finish the sign-in for its user,
	// nor is it finished before its user does.
	complete := "/v1/installs/" + in.ID + ":completeAuthorization"
	ticket := map[string]any{"ticket": loc.Query().Get("berth_ticket")}
	e.call("POST", complete, e.ward.token(t, "0190a1b2-0000-7000-8000-000000000002", map[string]any{"sid": "s2"}), ticket, 400, nil)
	e.call("POST", complete, agentToken, ticket, 400, nil)
	if names := e.tools("/mcp", agentToken); strings.Contains(strings.Join(names, " "), "mail__") {
		t.Fatalf("tools before its user finished the sign-in: %v", names)
	}
	e.call("POST", complete, userToken, ticket, 200, nil)
	e.call("POST", complete, userToken, ticket, 400, nil)
	// The state is spent: the callback has nowhere to send the browser
	// back to, and says so.
	if status, _ := callback(t, e, q.Get("state")); status != http.StatusBadRequest {
		t.Fatalf("a spent state: %d", status)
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

func callback(t *testing.T, e *env, state string) (int, *url.URL) {
	t.Helper()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	query := url.Values{"state": {state}, "code": {"code-1"}}
	res, err := noRedirect.Do(request(t, http.MethodGet, e.api+"/oauth/callback?"+query.Encode(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusFound {
		return res.StatusCode, nil
	}
	loc, err := res.Location()
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, loc
}

// signIn installs the authorization server's plugin for the user and
// signs in to it, returning the install's ID.
func signIn(t *testing.T, e *env, as *authServer, userToken string) string {
	t.Helper()
	manifest := mustJSON(t, map[string]any{"name": "Mail", "version": "1.0.0", "url": as.url + "/mcp", "auth": map[string]any{"type": "oauth2"}})
	e.call("POST", "/v1/admin/plugins:addRemote", e.operator, map[string]any{"pluginId": "mail", "version": "1.0.0", "manifestJson": string(manifest), "approve": true}, 200, nil)
	var in install
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "mail", "scope": "SCOPE_USER"}, 200, &in)
	var started struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}
	e.call("POST", "/v1/installs/"+in.ID+":authorize", userToken, map[string]any{"returnUrl": "https://app.test/plugins"}, 200, &started)
	u, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	as.mu.Lock()
	as.challenge, as.resource = q.Get("code_challenge"), q.Get("resource")
	as.mu.Unlock()
	if status, loc := callback(t, e, q.Get("state")); status != http.StatusFound || loc == nil || loc.Query().Get("berth_auth") != "confirm" {
		t.Fatalf("callback: %d %v", status, loc)
	} else {
		e.call("POST", "/v1/installs/"+in.ID+":completeAuthorization", userToken, map[string]any{"ticket": loc.Query().Get("berth_ticket")}, 200, nil)
	}
	return in.ID
}

// inbox calls the plugin's tool as the agent, from any goroutine.
func inbox(e *env, agentToken string) (string, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "mail__inbox", "arguments": map[string]any{}}})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.api+"/mcp", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+agentToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	data, err := readBody(res)
	if err != nil {
		return "", err
	}
	var answer struct {
		Result mcpResult `json:"result"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return "", fmt.Errorf("%d: %s", res.StatusCode, data)
	}
	if answer.Result.text() != "3 unread" {
		return "", fmt.Errorf("%d: %s", res.StatusCode, data)
	}
	return answer.Result.text(), nil
}

// Concurrent calls with an expiring access token renew it one at a time,
// each from the latest refresh token: none hands the authorization server
// a spent one, which would revoke the sign-in.
func TestOAuthConcurrentRefresh(t *testing.T) {
	e := start(t)
	// Tokens that expire within berth's minute of slack: every call
	// renews.
	as := startAuthServer(t, 30)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	agentToken := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})
	signIn(t, e, as, userToken)

	var wg sync.WaitGroup
	errc := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			if _, err := inbox(e, agentToken); err != nil {
				errc <- err
			}
		})
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Error(err)
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.revoked || as.refreshed == 0 {
		t.Fatalf("revoked %v after %d refreshes", as.revoked, as.refreshed)
	}
}
