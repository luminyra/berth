//go:build integration

package oauth

import (
	"crypto/rand"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

func TestDex(t *testing.T)      { testProvider(t, "dex") }
func TestKeycloak(t *testing.T) { testProvider(t, "keycloak") }

// Sign the fixture user in through the provider's login form and check
// that its UserInfo endpoint accepts the renewed access token.
func testProvider(t *testing.T, provider string) {
	port := os.Getenv("BERTH_TEST_" + strings.ToUpper(provider) + "_PORT")
	if port == "" {
		t.Skipf("run sh deploy/test-%s.sh", provider)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		t.Fatal("expected a loopback fixture")
	}
	origin := "http://127.0.0.1:" + port
	issuer, userInfo := origin, origin+"/userinfo"
	if provider == "keycloak" {
		issuer += "/realms/berth"
		userInfo = issuer + "/protocol/openid-connect/userinfo"
	}
	const callback = "http://127.0.0.1:9000/oauth/callback"
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := Client{HTTP: &http.Client{Jar: jar, Timeout: 10 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 6 || !strings.HasPrefix(r.URL.String(), issuer+"/") {
			return http.ErrUseLastResponse
		}
		return nil
	}}}
	server := &plugin.Server{URL: "https://mail.example.invalid/mcp", Auth: plugin.Auth{Type: plugin.AuthOAuth, OAuth: &plugin.OAuth{
		ClientID: "berth", Issuer: issuer, Scopes: []string{"openid", "email", "offline_access"},
	}}}
	ctx := t.Context()
	target := plugins.OAuthTarget{App: "app", Plugin: "mail", Server: server}
	if provider == "keycloak" {
		o := server.Auth.OAuth
		o.Scopes = []string{"openid", "email"}
		client.Registrations = []Registration{{
			App: target.App, Plugin: target.Plugin, Issuer: issuer, TokenURL: issuer + "/protocol/openid-connect/token",
			Resource: server.URL, ClientID: o.ClientID, ClientSecret: "fixture-client-secret", Scopes: o.Scopes, ScopeOnly: true,
		}}
	}
	state := rand.Text()
	start, flowData, err := client.Begin(ctx, target, callback, state)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, start, nil)
	if err != nil || req.URL.Query().Get("code_challenge_method") != "S256" || req.URL.Query().Get("code_challenge") == "" {
		t.Fatal("missing PKCE challenge")
	}
	res, err := client.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	_ = res.Body.Close()
	if readErr != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("login form: HTTP %d", res.StatusCode)
	}
	action := res.Request.URL.String()
	form := url.Values{"password": {"fixture-login"}}
	if provider == "keycloak" {
		match := regexp.MustCompile(`<form[^>]+action="([^"]+)"`).FindSubmatch(body)
		if len(match) != 2 {
			t.Fatal("missing Keycloak login form")
		}
		action = html.UnescapeString(string(match[1]))
		form.Set("username", "tester")
	} else {
		form.Set("login", "test@example.invalid")
	}
	if !strings.HasPrefix(action, issuer+"/") {
		t.Fatal("login action outside fixture")
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, action, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err = client.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	loc, err := res.Location()
	if err != nil || !strings.HasPrefix(loc.String(), callback+"?") || loc.Query().Get("state") != state || loc.Query().Get("code") == "" {
		t.Fatalf("provider did not return an authorization code, HTTP %d", res.StatusCode)
	}
	first, err := client.Exchange(ctx, flowData, loc.Query().Get("code"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Refresh == "" {
		t.Fatal("no refresh token")
	}
	next, err := client.Refresh(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, userInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+next.Access)
	res, err = client.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var profile struct{ Email string }
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&profile) != nil || profile.Email != "test@example.invalid" {
		t.Fatalf("renewed token: unexpected profile, HTTP %d", res.StatusCode)
	}
}
