// Package oauth signs users in to remote plugins' MCP servers with OAuth
// 2.1, as MCP's authorization specification describes: protected resource
// metadata (RFC 9728) names the authorization server, whose metadata (RFC
// 8414) gives its endpoints; berth registers itself dynamically (RFC 7591)
// unless the manifest names a client, and uses PKCE with S256 and resource
// indicators (RFC 8707).
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

// Client runs sign-ins.
type Client struct {
	// HTTP sends requests; guard it against private networks.
	HTTP *http.Client
	// Name is the client name berth registers as.
	Name string
}

var _ plugins.OAuth = Client{}

// flow is what a sign-in keeps until its callback.
type flow struct {
	Verifier     string `json:"verifier"`
	TokenURL     string `json:"token_url"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	RedirectURI  string `json:"redirect_uri"`
	Resource     string `json:"resource"`
}

type serverMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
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
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", req.URL.Redacted(), res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(v)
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
		root, _ := url.Parse(s.URL)
		root.Path = ""
		if err := c.getJSON(ctx, root.String()+"/.well-known/oauth-protected-resource", &prm); err != nil || len(prm.AuthorizationServers) == 0 {
			return "", errors.New("the server names no authorization server (RFC 9728 metadata)")
		}
	}
	return prm.AuthorizationServers[0], nil
}

func (c Client) metadata(ctx context.Context, issuer string) (serverMeta, error) {
	var m serverMeta
	for _, suffix := range []string{"oauth-authorization-server", "openid-configuration"} {
		u, err := wellKnown(issuer, suffix)
		if err != nil {
			return m, err
		}
		if err := c.getJSON(ctx, u, &m); err == nil && m.AuthorizationEndpoint != "" && m.TokenEndpoint != "" {
			return m, nil
		}
	}
	return m, fmt.Errorf("authorization server %s has no metadata", issuer)
}

// secure fails unless raw is an https URL, or one on the loopback
// interface, where plain http stays on the machine.
func secure(what, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("the %s: %w", what, err)
	}
	if u.Scheme == "https" && u.Host != "" {
		return u, nil
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); u.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback()) {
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
	body, _ := json.Marshal(map[string]any{
		"client_name": c.Name, "redirect_uris": []string{redirectURI}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.RegistrationEndpoint, strings.NewReader(string(body)))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return "", "", fmt.Errorf("registration: %s", res.Status)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil || out.ClientID == "" {
		return "", "", errors.New("registration returned no client")
	}
	return out.ClientID, out.ClientSecret, nil
}

// Begin prepares a sign-in to s.
func (c Client) Begin(ctx context.Context, s *plugin.Server, redirectURI, state string) (string, []byte, error) {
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
	if m.Issuer != "" && strings.TrimSuffix(m.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		return "", nil, fmt.Errorf("the authorization server's metadata names issuer %q, not %q", m.Issuer, issuer)
	}
	u, err := secure("authorization endpoint", m.AuthorizationEndpoint)
	if err != nil {
		return "", nil, err
	}
	if _, err := secure("token endpoint", m.TokenEndpoint); err != nil {
		return "", nil, err
	}
	f := flow{TokenURL: m.TokenEndpoint, RedirectURI: redirectURI, Resource: s.URL, Verifier: rand.Text() + rand.Text()}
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
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	// The endpoint's own query keeps only what berth does not set: it must
	// not replace the state, the redirect URI or the PKCE challenge.
	for k, v := range u.Query() {
		if _, set := q[k]; !set {
			q[k] = v
		}
	}
	u.RawQuery = q.Encode()
	raw, err := json.Marshal(f)
	return u.String(), raw, err
}

func (c Client) token(ctx context.Context, tokenURL string, form url.Values, f flow) (plugins.Token, error) {
	if _, err := secure("token endpoint", tokenURL); err != nil {
		return plugins.Token{}, err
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
	res, err := c.HTTP.Do(req)
	if err != nil {
		return plugins.Token{}, err
	}
	defer res.Body.Close()
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return plugins.Token{}, fmt.Errorf("token: %s", res.Status)
	}
	if res.StatusCode != http.StatusOK || out.AccessToken == "" {
		return plugins.Token{}, fmt.Errorf("token: %s %s", res.Status, out.Error)
	}
	t := plugins.Token{Access: out.AccessToken, Refresh: out.RefreshToken, TokenURL: tokenURL, ClientID: f.ClientID, ClientSecret: f.ClientSecret, Resource: f.Resource}
	if out.ExpiresIn > 0 {
		t.Expiry = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	return t, nil
}

// Exchange trades the callback's code for tokens.
func (c Client) Exchange(ctx context.Context, raw []byte, code string) (plugins.Token, error) {
	var f flow
	if err := json.Unmarshal(raw, &f); err != nil {
		return plugins.Token{}, err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {f.RedirectURI},
		"code_verifier": {f.Verifier}, "resource": {f.Resource}}
	if f.ClientSecret == "" {
		form.Set("client_id", f.ClientID)
	}
	return c.token(ctx, f.TokenURL, form, f)
}

// Refresh renews tokens.
func (c Client) Refresh(ctx context.Context, t plugins.Token) (plugins.Token, error) {
	f := flow{ClientID: t.ClientID, ClientSecret: t.ClientSecret, Resource: t.Resource}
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
