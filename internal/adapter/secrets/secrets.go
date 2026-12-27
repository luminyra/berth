// Package secrets seals credentials at rest with seal/safe, the keyring
// coffer uses too, and mints the bridge tokens of plugin pages.
package secrets

import (
	"context"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/seal"
	"github.com/luminyra/seal/safe"
)

// Sealer seals with a keyring, binding each sealed value to its ad.
type Sealer struct{ K *safe.Keyring }

var _ plugins.Sealer = Sealer{}

func (s Sealer) Seal(plain, ad string) string { return s.K.SealString(plain, ad) }

func (s Sealer) Open(sealed, ad string) (string, error) { return s.K.OpenString(sealed, ad) }

// BridgeScope is the scope of a page's bridge token.
const BridgeScope = "berth.bridge"

// Pages mints bridge tokens: short-lived seal tokens of scope berth.bridge
// whose claims name one install's page of one user.
type Pages struct {
	Signer *seal.Signer
	// Audience is berth's API, which alone takes the tokens.
	Audience string
	TTL      time.Duration
}

var _ plugins.PageTokens = Pages{}

// Claims of a bridge token beyond the standard ones.
const (
	ClaimInstall  = "install_id"
	ClaimPlugin   = "plugin_id"
	ClaimPage     = "page_id"
	ClaimVersion  = "plugin_version"
	ClaimOrg      = "org_id"
	ClaimOrgRoles = "org_roles"
)

func (p Pages) Mint(ctx context.Context, g plugins.PageGrant) (string, time.Time, error) {
	ttl := p.TTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	extra := map[string]any{ClaimInstall: g.InstallID, ClaimPlugin: g.PluginID, ClaimPage: g.PageID, ClaimVersion: g.Version}
	if g.Org != "" {
		extra[ClaimOrg] = g.Org
		extra[ClaimOrgRoles] = g.OrgRoles
	}
	tok, err := p.Signer.Sign(ctx, seal.Token{Subject: g.User, Tenant: g.App, Audience: []string{p.Audience}, Scopes: []string{BridgeScope}, TTL: ttl, Extra: extra})
	return tok, time.Now().Add(ttl), err
}
