package berth

import (
	"strings"
	"testing"
)

func TestOAuthClientConfiguration(t *testing.T) {
	const block = `
[[oauth_clients]]
app="app-1"
plugin="mail"
issuer="https://example.invalid/realm"
resource="https://mail.invalid/mcp"
token_url="https://example.invalid/token"
client_id="client"
client_secret="fixture"
scopes=["openid","email"]
scope_only=true
access_type_offline=true
`
	cfg, err := load(t, valid(t)+block)
	if err != nil || len(cfg.OAuthClients) != 1 || !cfg.OAuthClients[0].AccessTypeOffline || !cfg.OAuthClients[0].ScopeOnly {
		t.Fatalf("registration: %v", err)
	}
	for _, bad := range []string{block + block, strings.Replace(block, "app-1", "unknown", 1), strings.Replace(block, "https:", "http:", 1), strings.Replace(block, "fixture", "", 1)} {
		if _, err := load(t, valid(t)+bad); err == nil {
			t.Fatal("invalid OAuth registration")
		}
	}
}
