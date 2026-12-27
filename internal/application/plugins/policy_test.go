//go:build integration

package plugins_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

func TestUpdateRespectsVersionPin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "mail", "send")
	m := &plugin.Manifest{ID: "mail", Name: "Mail", Runtime: plugin.Hosted, Version: "2.0.0"}
	if err := f.store.AddVersion(ctx, plugin.Version{PluginID: "mail", Version: m.Version, Manifest: m, Review: plugin.Approved, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	policy := plugin.AppPlugin{App: user.App, PluginID: m.ID, Allowed: true, Pinned: "1.0.0"}
	if _, err := f.service.SetAppPlugin(ctx, policy); err != nil {
		t.Fatal(err)
	}
	update := plugins.UpdateRequest{Caller: user, InstallID: "i-mail", Change: plugin.Change{Version: &m.Version}}
	if _, err := f.service.UpdateInstall(ctx, update); !errors.Is(err, plugin.ErrInvalid) {
		t.Fatalf("unpinned target: %v", err)
	}
	if got, err := f.store.Install(ctx, update.InstallID); err != nil || got.Version != policy.Pinned {
		t.Fatalf("changed installed version: %+v, %v", got, err)
	}
	policy.Pinned = ""
	if _, err := f.service.SetAppPlugin(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.UpdateInstall(ctx, update); err != nil || got.Version != m.Version {
		t.Fatalf("update after unpinning: %+v, %v", got, err)
	}
}

type discoveryRuntime struct {
	*echo
	lists int
}

func (r *discoveryRuntime) Tools(context.Context, plugins.Target) ([]plugin.Tool, error) {
	r.lists++
	return []plugin.Tool{{Name: "send"}}, nil
}

// A queued hook is resolved at delivery time. A separate replica may
// also discover tools. Both must pick up a change in the app's policy.
func TestRemoteRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	m := &plugin.Manifest{ID: "mail", Name: "Mail", Runtime: plugin.Remote, Version: "1.0.0", Server: &plugin.Server{URL: "https://example.invalid/mcp"}, Hooks: &plugin.Hooks{URL: "https://example.invalid/hooks", Events: []string{"message.created"}}}
	if err := f.store.AddVersion(ctx, plugin.Version{PluginID: m.ID, Version: m.Version, Manifest: m, Review: plugin.Approved, CreatedAt: time.Now(), HookSecret: "fixture"}); err != nil {
		t.Fatal(err)
	}
	in := plugin.NewInstall("i-mail", user.App, plugin.UserScope, user.User, m.ID, m.Version, nil, true, user.User, time.Now())
	if err := f.store.SaveInstall(ctx, in); err != nil {
		t.Fatal(err)
	}
	runtime := &discoveryRuntime{echo: &f.runtime}
	other, err := plugins.New(plugins.Options{Store: f.store, Blobs: blobs.Dir(t.TempDir()), IDs: ids.V7{}, Runtime: runtime, Sealer: noSeal{}, Apps: map[string]plugins.AppPolicy{user.App: {Open: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, n, err := f.service.PublishEvent(ctx, plugins.AppEvent{App: user.App, Users: []string{user.User}, Type: "message.created"}); err != nil || n != 1 {
		t.Fatalf("queued %d, %v", n, err)
	}
	if hook, err := other.HookOf(ctx, in.ID()); err != nil || hook.URL != m.Hooks.URL {
		t.Fatalf("initial hook: %q, %v", hook.URL, err)
	}
	policy := plugin.AppPlugin{App: user.App, PluginID: m.ID, Allowed: false}
	if _, err := f.service.SetAppPlugin(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if hook, err := other.HookOf(ctx, in.ID()); !errors.Is(err, plugin.ErrNotFound) || hook.URL != "" {
		t.Fatalf("revoked hook: %q, %v", hook.URL, err)
	}
	if tools, err := other.InstallTools(ctx, user, in.ID()); !errors.Is(err, plugin.ErrNotAllowed) || len(tools) != 0 || runtime.lists != 0 {
		t.Fatalf("revoked discovery: %d tools, %d calls, %v", len(tools), runtime.lists, err)
	}
	policy.Allowed = true
	if _, err := f.service.SetAppPlugin(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if tools, err := other.InstallTools(ctx, user, in.ID()); err != nil || len(tools) != 1 || runtime.lists != 1 {
		t.Fatalf("permitted discovery: %d tools, %d calls, %v", len(tools), runtime.lists, err)
	}
	if err := f.store.SetReview(ctx, m.ID, m.Version, plugin.Rejected, ""); err != nil {
		t.Fatal(err)
	}
	if tools, err := other.InstallTools(ctx, user, in.ID()); !errors.Is(err, plugin.ErrNotApproved) || len(tools) != 0 || runtime.lists != 1 {
		t.Fatalf("cached discovery after review: %d tools, %d calls, %v", len(tools), runtime.lists, err)
	}
}
