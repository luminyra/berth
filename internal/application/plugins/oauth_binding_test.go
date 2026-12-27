package plugins

import (
	"testing"

	"github.com/luminyra/berth/internal/domain/plugin"
)

func TestOAuthTokenBinding(t *testing.T) {
	binding := &OAuthBinding{App: "app", Plugin: "mail", Issuer: "https://issuer.test", Scopes: []string{"mail.read"}}
	token := Token{Binding: binding, ClientID: "client", Resource: "https://mail.test/mcp"}
	settings := plugin.OAuth{Issuer: binding.Issuer, ClientID: token.ClientID, Scopes: binding.Scopes}
	target := OAuthTarget{App: binding.App, Plugin: binding.Plugin, Server: &plugin.Server{URL: token.Resource, Auth: plugin.Auth{OAuth: &settings}}}
	if !token.matches(target) {
		t.Fatal("matching token refused")
	}
	settings.Scopes = []string{"mail.send"}
	if token.matches(target) {
		t.Fatal("token crossed a change of scopes")
	}
	settings.Scopes = binding.Scopes
	settings.Issuer = "https://other.test"
	if token.matches(target) {
		t.Fatal("token crossed an issuer change")
	}
	target.Server.URL = "https://other.test/mcp"
	token.Binding = nil
	if token.matches(target) {
		t.Fatal("legacy token crossed a change of resource")
	}
	target.Server.URL = token.Resource
	if !token.matches(target) {
		t.Fatal("legacy token for its original resource refused")
	}
}
