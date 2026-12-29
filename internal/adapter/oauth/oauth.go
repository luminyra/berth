// Package oauth signs users in to remote plugins' MCP servers with OAuth
// 2.1, as MCP's authorization specification describes: protected resource
// metadata (RFC 9728) names the authorization server, whose metadata (RFC
// 8414) gives its endpoints; berth registers itself dynamically (RFC 7591)
// unless the manifest names a client, and uses PKCE with S256 and resource
// indicators (RFC 8707).
package oauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/trans"
	"github.com/luminyra/veto"
)

// Client runs sign-ins.
type Client struct {
	// HTTP sends requests; guard it against private networks.
	HTTP *http.Client
	// Name is the client name berth registers as.
	Name          string
	Registrations []Registration
}

var _ plugins.OAuth = Client{}

type serverMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
}

func decodeResponse(res *http.Response, dst any) error {
	return (trans.JSONBody{MaxBytes: 1 << 20}).Decode(res.Body, dst)
}

func (c Client) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", req.URL.Redacted(), res.Status)
	}
	return decodeResponse(res, v)
}

// wellKnown inserts a well-known suffix before a URL's path, as RFC 8414
// and RFC 9728 do.
func wellKnown(raw, suffix string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	p := strings.TrimSuffix(u.Path, "/")
	u.Path = "/.well-known/" + suffix + p
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

// issuer finds the authorization server of a resource.
func (c Client) issuer(ctx context.Context, s *plugin.Server) (string, error) {
	if s.Auth.OAuth != nil && s.Auth.OAuth.Issuer != "" {
		return s.Auth.OAuth.Issuer, nil
	}
	var prm struct {
		AuthorizationServers []string `json:"authorization_servers"`
	}
	u, err := wellKnown(s.URL, "oauth-protected-resource")
	if err != nil {
		return "", err
	}
	if err := c.getJSON(ctx, u, &prm); err != nil || len(prm.AuthorizationServers) == 0 {
		// A failed decode can leave a partial list. Only trust the fallback's own metadata.
		prm.AuthorizationServers = nil
		root, _ := url.Parse(s.URL)
		root.Path = ""
		if err := c.getJSON(ctx, root.String()+"/.well-known/oauth-protected-resource", &prm); err != nil || len(prm.AuthorizationServers) == 0 {
			return "", errors.New("the server names no authorization server (RFC 9728 metadata)")
		}
	}
	return prm.AuthorizationServers[0], nil
}

func (c Client) metadata(ctx context.Context, issuer string) (serverMeta, error) {
	u, err := secure("issuer", issuer)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return serverMeta{}, errors.New("invalid authorization server issuer")
	}
	// RFC 8414 inserts its path before the issuer path. OpenID Connect
	// appends the discovery path, including for realms and tenant IDs.
	primary, err := wellKnown(issuer, "oauth-authorization-server")
	if err != nil {
		return serverMeta{}, err
	}
	paths := []string{primary, strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"}
	if strings.Trim(u.Path, "/") != "" {
		legacy, err := wellKnown(issuer, "openid-configuration")
		if err != nil {
			return serverMeta{}, err
		}
		paths = append(paths, legacy)
	}
	for _, path := range paths {
		var m serverMeta
		if err := c.getJSON(ctx, path, &m); err == nil && m.AuthorizationEndpoint != "" && m.TokenEndpoint != "" {
			return m, nil
		}
	}
	return serverMeta{}, fmt.Errorf("authorization server %s has no metadata", issuer)
}

// secure fails unless raw is an https URL, or one on the loopback
// interface, where plain http stays on the machine.
func secure(what, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("the %s: %w", what, err)
	}
	if u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("invalid %s", what)
	}
	if u.Scheme == "https" {
		return u, nil
	}
	if u.Scheme == "http" && veto.Loopback(u.Hostname()) {
		return u, nil
	}
	return nil, fmt.Errorf("the %s is not https", what)
}

func (c Client) register(ctx context.Context, m serverMeta, redirectURI string) (id, secret string, err error) {
	if m.RegistrationEndpoint == "" {
		return "", "", errors.New("the authorization server takes no dynamic registration and the manifest names no client")
	}
	if _, err := secure("registration endpoint", m.RegistrationEndpoint); err != nil {
		return "", "", err
	}
	body, err := json.Marshal(map[string]any{
		"client_name": c.Name, "redirect_uris": []string{redirectURI}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode/100 != 2 {
		return "", "", fmt.Errorf("registration: %s", res.Status)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := decodeResponse(res, &out); err != nil || out.ClientID == "" {
		return "", "", errors.New("registration returned no client")
	}
	return out.ClientID, out.ClientSecret, nil
}

// Begin prepares a sign-in to s.
func (c Client) Begin(ctx context.Context, target plugins.OAuthTarget, redirectURI, state string) (string, *plugins.OAuthFlow, error) {
	r, err := c.registration(target)
	if err != nil {
		return "", nil, err
	}
	s := target.Server
	issuer, err := c.issuer(ctx, s)
	if err != nil {
		return "", nil, err
	}
	m, err := c.metadata(ctx, issuer)
	if err != nil {
		return "", nil, err
	}
	// RFC 8414 §3.3: the metadata must be the issuer's own, so that a
	// resource cannot pass off another server's endpoints as its issuer's.
	if strings.TrimSuffix(m.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		return "", nil, fmt.Errorf("the authorization server's metadata names issuer %q, not %q", m.Issuer, issuer)
	}
	if len(m.CodeChallengeMethods) > 0 && !slices.Contains(m.CodeChallengeMethods, "S256") {
		return "", nil, errors.New("authorization server does not support S256")
	}
	if r != nil && (m.Issuer != r.Issuer || m.TokenEndpoint != r.TokenURL) {
		return "", nil, errRegistration
	}
	u, err := secure("authorization endpoint", m.AuthorizationEndpoint)
	if err != nil {
		return "", nil, err
	}
	if _, err := secure("token endpoint", m.TokenEndpoint); err != nil {
		return "", nil, err
	}
	f := &plugins.OAuthFlow{TokenURL: m.TokenEndpoint, RedirectURI: redirectURI, Resource: s.URL, Verifier: rand.Text() + rand.Text()}
	var scopes []string
	if o := s.Auth.OAuth; o != nil {
		f.ClientID, scopes = o.ClientID, o.Scopes
	}
	if f.ClientID == "" {
		if f.ClientID, f.ClientSecret, err = c.register(ctx, m, redirectURI); err != nil {
			return "", nil, err
		}
	}
	sum := sha256.Sum256([]byte(f.Verifier))
	q := url.Values{
		"response_type": {"code"}, "client_id": {f.ClientID}, "redirect_uri": {redirectURI}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {s.URL},
	}
	if r != nil {
		f.Binding = &plugins.OAuthBinding{App: r.App, Plugin: r.Plugin, Issuer: r.Issuer, Scopes: slices.Clone(scopes)}
		if r.ScopeOnly {
			q.Del("resource")
		}
		if r.AccessTypeOffline {
			q.Set("access_type", "offline")
		}
	}
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	// The endpoint's own query keeps only what berth does not set: it must
	// not replace the state, the redirect URI or the PKCE challenge.
	for k, v := range u.Query() {
		if _, set := q[k]; !set && k != "resource" {
			q[k] = v
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), f, nil
}

func (c Client) token(ctx context.Context, tokenURL string, form url.Values, f *plugins.OAuthFlow) (plugins.Token, error) {
	if _, err := secure("token endpoint", tokenURL); err != nil {
		return plugins.Token{}, err
	}
	r, err := c.bound(f)
	if err != nil {
		return plugins.Token{}, err
	}
	if r != nil {
		form.Set("client_secret", r.ClientSecret)
		if r.ScopeOnly {
			form.Del("resource")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return plugins.Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if f.ClientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(f.ClientID), url.QueryEscape(f.ClientSecret))
	}
	// Never replay authorization codes, refresh tokens or secrets on a redirect.
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return plugins.Token{}, err
	}
	defer func() { _ = res.Body.Close() }()
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	if err := decodeResponse(res, &out); err != nil {
		return plugins.Token{}, fmt.Errorf("token: %s", res.Status)
	}
	if res.StatusCode != http.StatusOK || out.AccessToken == "" {
		// Report standard token errors (RFC 6749 §5.2), never arbitrary
		// provider text that might echo a grant or client secret.
		switch out.Error {
		case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope":
			return plugins.Token{}, fmt.Errorf("token: %s %s", res.Status, out.Error)
		}
		return plugins.Token{}, fmt.Errorf("token: %s", res.Status)
	}
	t := plugins.Token{Binding: f.Binding, Access: out.AccessToken, Refresh: out.RefreshToken, TokenURL: tokenURL, ClientID: f.ClientID, ClientSecret: f.ClientSecret, Resource: f.Resource}
	if out.ExpiresIn > 0 {
		t.Expiry = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	return t, nil
}

// Exchange trades the callback's code for tokens.
func (c Client) Exchange(ctx context.Context, f *plugins.OAuthFlow, code string) (plugins.Token, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {f.RedirectURI},
		"code_verifier": {f.Verifier}, "resource": {f.Resource}}
	if f.ClientSecret == "" {
		form.Set("client_id", f.ClientID)
	}
	return c.token(ctx, f.TokenURL, form, f)
}

// Refresh renews tokens.
func (c Client) Refresh(ctx context.Context, t plugins.Token) (plugins.Token, error) {
	f := &plugins.OAuthFlow{Binding: t.Binding, TokenURL: t.TokenURL, ClientID: t.ClientID, ClientSecret: t.ClientSecret, Resource: t.Resource}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}, "resource": {t.Resource}}
	if f.ClientSecret == "" {
		form.Set("client_id", f.ClientID)
	}
	nt, err := c.token(ctx, t.TokenURL, form, f)
	if err == nil && nt.Refresh == "" {
		nt.Refresh = t.Refresh
	}
	return nt, err
}
