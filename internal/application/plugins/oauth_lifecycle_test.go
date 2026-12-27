//go:build integration

package plugins_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

type loginProvider struct {
	plugins.OAuth
	duringExchange func()
	exchanges      int
}

func (*loginProvider) Begin(_ context.Context, t plugins.OAuthTarget, _, state string) (string, *plugins.OAuthFlow, error) {
	return state, &plugins.OAuthFlow{Resource: t.Server.URL}, nil
}

func (p *loginProvider) Exchange(_ context.Context, f *plugins.OAuthFlow, code string) (plugins.Token, error) {
	p.exchanges++
	if run := p.duringExchange; run != nil {
		p.duringExchange = nil
		run()
	}
	return plugins.Token{Resource: f.Resource, Access: code}, nil
}

func TestLoginLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	provider := &loginProvider{}
	service, err := plugins.New(plugins.Options{
		Store: f.store, Blobs: blobs.Dir(t.TempDir()), Sealer: noSeal{}, Runtime: &f.runtime, IDs: ids.V7{},
		Apps: map[string]plugins.AppPolicy{"app": {Open: true}}, CallbackURL: "https://example.test/callback", OAuth: provider,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1", "2"} {
		m := &plugin.Manifest{ID: "mail", Name: "Mail", Version: version, Runtime: plugin.Remote, Server: &plugin.Server{URL: "https://mail.test/" + version, Auth: plugin.Auth{Type: plugin.AuthOAuth}}}
		if err := f.store.AddVersion(ctx, plugin.Version{PluginID: "mail", Version: version, Review: plugin.Approved, Manifest: m, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	// Setup before enabling the plugin must still work.
	if err := f.store.SaveInstall(ctx, plugin.NewInstall("in", "app", plugin.UserScope, "u1", "mail", "1", nil, false, "u1", time.Now())); err != nil {
		t.Fatal(err)
	}
	start := func() string {
		t.Helper()
		state, err := service.StartAuthorization(ctx, user, "in", "")
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	finish := func(state, code string, ok bool) {
		t.Helper()
		_, err := service.CompleteAuthorization(ctx, state, code, "")
		if ok && err != nil || !ok && !errors.Is(err, plugin.ErrAuthorization) {
			t.Fatalf("finish %s: %v", code, err)
		}
	}
	check := func(access string, signedIn bool) {
		t.Helper()
		info, err := service.GetInstall(ctx, user, "in")
		if err != nil || info.SignedIn != signedIn {
			t.Fatalf("signed in=%t, want %t, err=%v", info.SignedIn, signedIn, err)
		}
		creds, err := f.store.Credentials(ctx, "in")
		if err != nil {
			t.Fatal(err)
		}
		var token plugins.Token
		if err := json.Unmarshal([]byte(creds[plugin.OAuthName]), &token); err != nil || token.Access != access {
			t.Fatalf("wrong stored token: %v", err)
		}
	}
	upgrade := func(version string) {
		t.Helper()
		if _, err := service.UpdateInstall(ctx, plugins.UpdateRequest{Caller: user, InstallID: "in", Change: plugin.Change{Version: &version}}); err != nil {
			t.Fatal(err)
		}
	}
	finish(start(), "first", true)
	check("first", true)
	old := start()
	upgrade("2")
	check("first", false)
	finish(old, "stale", false)
	if provider.exchanges != 1 {
		t.Fatal("exchanged a stale authorization")
	}
	finish(start(), "second", true)
	check("second", true)
	// The provider replies after another tab has completed a sign-in.
	provider.duringExchange = func() { finish(start(), "latest", true) }
	finish(start(), "late", false)
	check("latest", true)
	provider.duringExchange = func() { upgrade("1") }
	finish(start(), "superseded", false)
	check("latest", false)
}
