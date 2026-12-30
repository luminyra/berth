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
		Apps: map[string]plugins.AppPolicy{"app": {Open: true, ReturnURLs: []string{"https://app.test/"}}}, CallbackURL: "https://example.test/callback", OAuth: provider,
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
		state, err := service.StartAuthorization(ctx, user, "in", "https://app.test/plugins")
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	arrive := func(state, code string) string {
		t.Helper()
		back, err := service.ReturnAuthorization(ctx, state, code, "")
		if err != nil || back.Query().Get("berth_auth") != "confirm" {
			t.Fatalf("return %s: %v, %v", code, back, err)
		}
		return back.Query().Get("berth_ticket")
	}
	finish := func(state, code string, ok bool) {
		t.Helper()
		err := service.CompleteAuthorization(ctx, user, "in", arrive(state, code))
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
	upgrade("2")

	// A sign-in needs an app to return to, where its user is known.
	if _, err := service.StartAuthorization(ctx, user, "in", ""); !errors.Is(err, plugin.ErrInvalid) {
		t.Fatalf("a sign-in without a return URL: %v", err)
	}
	// Whoever consents, only the user who started the sign-in finishes it,
	// and the attempts of others neither store a token nor spend it.
	ticket := arrive(start(), "theirs")
	before := provider.exchanges
	for name, c := range map[string]plugins.Caller{
		"another user":       {App: "app", User: "u2"},
		"an agent of theirs": {App: "app", User: "u1", Agent: "machine"},
		"a user of an app":   {App: "other", User: "u1"},
		"nobody":             {App: "app"},
		"an organization's":  {App: "app", User: "u2", Org: "u1", OrgRoles: []string{"owner"}},
	} {
		if err := service.CompleteAuthorization(ctx, c, "in", ticket); !errors.Is(err, plugin.ErrAuthorization) {
			t.Errorf("finished by %s: %v", name, err)
		}
	}
	if err := service.CompleteAuthorization(ctx, user, "in", "x"+ticket); !errors.Is(err, plugin.ErrAuthorization) {
		t.Errorf("an unknown ticket: %v", err)
	}
	if provider.exchanges != before {
		t.Fatalf("exchanged %d codes for others", provider.exchanges-before)
	}
	if err := service.CompleteAuthorization(ctx, user, "in", ticket); err != nil {
		t.Fatal(err)
	}
	check("theirs", true)
	if err := service.CompleteAuthorization(ctx, user, "in", ticket); !errors.Is(err, plugin.ErrAuthorization) {
		t.Fatalf("a spent ticket: %v", err)
	}
}
