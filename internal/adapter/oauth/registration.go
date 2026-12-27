package oauth

import (
	"errors"
	"slices"
	"strings"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

// Registration binds one operator-owned client to one app and plugin.
// Its secret never belongs to a manifest or a saved grant.
type Registration struct {
	App          string   `toml:"app"`
	Plugin       string   `toml:"plugin"`
	Resource     string   `toml:"resource"`
	Issuer       string   `toml:"issuer"`
	TokenURL     string   `toml:"token_url"`
	ClientID     string   `toml:"client_id"`
	ClientSecret string   `toml:"client_secret" secret:"true"`
	Scopes       []string `toml:"scopes"`
	// ScopeOnly omits RFC 8707 parameters for scope-based providers.
	ScopeOnly bool `toml:"scope_only"`
	// AccessTypeOffline requests a refresh token from providers using this extension.
	AccessTypeOffline bool `toml:"access_type_offline"`
}

// Check validates a static registration at configuration load time.
func (r Registration) Check() error {
	if !plugin.ValidID(r.Plugin) || r.App == "" || r.ClientID == "" || r.ClientSecret == "" || len(r.Scopes) == 0 {
		return errors.New("requires an app, plugin, client ID, secret and scopes")
	}
	for _, scope := range r.Scopes {
		if scope == "" || strings.ContainsAny(scope, " \t\r\n") {
			return errors.New("each scope must be a single value")
		}
	}
	for name, raw := range map[string]string{"issuer": r.Issuer, "resource": r.Resource, "token endpoint": r.TokenURL} {
		u, err := secure(name, raw)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid OAuth " + name)
		}
	}
	return nil
}

var errRegistration = errors.New("sign-in does not match the configured OAuth client")

// registration reserves a configured client ID and its app/plugin pair.
// A mismatch must not fall back to a public client or dynamic registration.
func (c Client) registration(t plugins.OAuthTarget) (*Registration, error) {
	o := t.Server.Auth.OAuth
	reserved := false
	for i := range c.Registrations {
		r := &c.Registrations[i]
		if r.App == t.App && r.Plugin == t.Plugin {
			if o == nil || r.ClientID != o.ClientID || r.Issuer != o.Issuer || r.Resource != t.Server.URL || !slices.Equal(r.Scopes, o.Scopes) {
				return nil, errRegistration
			}
			return r, nil
		}
		if o != nil && r.ClientID == o.ClientID {
			reserved = true
		}
	}
	if reserved {
		return nil, errRegistration
	}
	return nil, nil
}

// Resolve the current secret again at exchange and refresh, so a rotation
// takes effect immediately and a removed registration cannot be reused.
func (c Client) bound(f *plugins.OAuthFlow) (*Registration, error) {
	b := f.Binding
	if b == nil {
		return nil, nil
	}
	for i := range c.Registrations {
		r := &c.Registrations[i]
		if r.App == b.App && r.Plugin == b.Plugin && r.Issuer == b.Issuer && r.ClientID == f.ClientID &&
			r.TokenURL == f.TokenURL && r.Resource == f.Resource && slices.Equal(r.Scopes, b.Scopes) {
			return r, nil
		}
	}
	return nil, errRegistration
}
