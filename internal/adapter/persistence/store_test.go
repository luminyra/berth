//go:build integration

package persistence_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/persistence"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/writ"
)

func newStore(t testing.TB) *persistence.Store {
	return persistence.New(casktest.Open(t, "BERTH_TEST_DATABASE_URL", migrations.FS))
}

func manifest(id, version string) *plugin.Manifest {
	return &plugin.Manifest{ID: id, Name: id, Runtime: plugin.Remote, Version: version, Server: &plugin.Server{URL: "https://mcp.example/" + id, Auth: plugin.Auth{Type: plugin.AuthNone}}}
}

func TestCatalogAndInstalls(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)

	// A version creates its plugin; the same version twice conflicts.
	v := plugin.Version{PluginID: "demo", Version: "1.0.0", Review: plugin.Approved, Manifest: manifest("demo", "1.0.0"), CreatedAt: now}
	if err := s.AddVersion(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := s.AddVersion(ctx, v); !errors.Is(err, plugin.ErrConflict) {
		t.Fatalf("second AddVersion: %v", err)
	}
	got, err := s.Version(ctx, "demo", "1.0.0")
	if err != nil || got.Manifest.Server.URL != "https://mcp.example/demo" || got.Review != plugin.Approved {
		t.Fatalf("Version: %+v %v", got, err)
	}
	if _, err := s.Version(ctx, "demo", "9.9.9"); !errors.Is(err, plugin.ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
	if err := s.SetReview(ctx, "demo", "1.0.0", plugin.Rejected, "bad"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Version(ctx, "demo", "1.0.0"); got.Review != plugin.Rejected || got.ReviewNote != "bad" {
		t.Fatalf("after review: %+v", got)
	}

	// Installs are saved by revision: a stale one conflicts.
	in := plugin.NewInstall("i1", "app", plugin.UserScope, "u1", "demo", "1.0.0", map[string]any{"a": 1.0}, true, "u1", now)
	if err := s.SaveInstall(ctx, in); err != nil {
		t.Fatal(err)
	}
	stale, err := s.Install(ctx, "i1")
	if err != nil {
		t.Fatal(err)
	}
	enabled := false
	in2, _ := s.Install(ctx, "i1")
	in2.Apply(plugin.Change{Enabled: &enabled}, "u1", now)
	if err := s.SaveInstall(ctx, in2); err != nil {
		t.Fatal(err)
	}
	stale.Apply(plugin.Change{Permissions: map[string]plugin.Permission{"x": plugin.Deny}}, "u1", now)
	if err := s.SaveInstall(ctx, stale); !errors.Is(err, writ.ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	if err := s.SaveInstall(ctx, plugin.NewInstall("i2", "app", plugin.UserScope, "u1", "demo", "1.0.0", nil, true, "u1", now)); !errors.Is(err, plugin.ErrConflict) {
		t.Fatalf("second install of the plugin: %v", err)
	}
	list, err := s.Installs(ctx, "app", plugins.Owner{Scope: plugin.UserScope, ID: "u1"})
	if err != nil || len(list) != 1 || list[0].Enabled || list[0].Options["a"] != 1.0 {
		t.Fatalf("Installs: %+v %v", list, err)
	}

	// Credentials are kept sealed, as given.
	if err := s.SetCredential(ctx, "i1", "token", "sealed-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCredential(ctx, "i1", "token", "sealed-2"); err != nil {
		t.Fatal(err)
	}
	creds, err := s.Credentials(ctx, "i1")
	if err != nil || creds["token"] != "sealed-2" {
		t.Fatalf("Credentials: %v %v", creds, err)
	}

	// A sign-in's state is taken once.
	if err := s.SaveAuthState(ctx, plugins.AuthState{State: "st", InstallID: "i1", App: "app", User: "u1", Flow: "f", ExpiresAt: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if a, err := s.TakeAuthState(ctx, "st"); err != nil || a.InstallID != "i1" {
		t.Fatalf("TakeAuthState: %+v %v", a, err)
	}
	if _, err := s.TakeAuthState(ctx, "st"); !errors.Is(err, plugin.ErrNotFound) {
		t.Fatalf("second TakeAuthState: %v", err)
	}

	// Removing the install removes its credentials.
	cur, _ := s.Install(ctx, "i1")
	cur.Remove("u1", now)
	if err := s.DeleteInstall(ctx, cur); err != nil {
		t.Fatal(err)
	}
	if creds, _ := s.Credentials(ctx, "i1"); len(creds) != 0 {
		t.Fatalf("credentials after uninstall: %v", creds)
	}
}

func TestApprovals(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.AddVersion(ctx, plugin.Version{PluginID: "demo", Version: "1.0.0", Review: plugin.Approved, Manifest: manifest("demo", "1.0.0"), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveInstall(ctx, plugin.NewInstall("i1", "app", plugin.UserScope, "u1", "demo", "1.0.0", nil, true, "u1", now)); err != nil {
		t.Fatal(err)
	}
	a := plugin.NewApproval("a1", plugin.Approval{
		App: "app", InstallID: "i1", PluginID: "demo", Tool: "wipe", Call: json.RawMessage(`{"tool":"demo__wipe"}`),
		Digest: "d1", Caller: "machine_1", Owner: "u1", InstallRevision: 1,
	}, json.RawMessage(`{}`), now, time.Hour)
	if err := s.SaveApproval(ctx, a); err != nil {
		t.Fatal(err)
	}
	key := plugins.ApprovalKey{App: "app", InstallID: "i1", InstallRevision: 1, Caller: "machine_1", Digest: "d1"}
	found, err := s.FindApproval(ctx, key)
	if err != nil || found.ID() != "a1" || found.State != plugin.ApprovalPending || found.InstallRevision != 1 {
		t.Fatalf("FindApproval: %+v %v", found, err)
	}
	for _, change := range []func(*plugins.ApprovalKey){
		func(k *plugins.ApprovalKey) { k.App = "another" },
		func(k *plugins.ApprovalKey) { k.InstallID = "another" },
		func(k *plugins.ApprovalKey) { k.InstallRevision++ },
		func(k *plugins.ApprovalKey) { k.Caller = "another" },
		func(k *plugins.ApprovalKey) { k.Endpoint = "demo" },
		func(k *plugins.ApprovalKey) { k.Digest = "another" },
	} {
		other := key
		change(&other)
		if _, err := s.FindApproval(ctx, other); !errors.Is(err, plugin.ErrNotFound) {
			t.Fatalf("approval matched another call %+v: %v", other, err)
		}
	}
	pending, err := s.Approvals(ctx, plugins.ApprovalFilter{App: "app", Owners: []string{"u1"}, State: plugin.ApprovalPending, Limit: 10})
	if err != nil || len(pending) != 1 {
		t.Fatalf("Approvals: %v %v", pending, err)
	}
	// Two deciders: the second, holding the lock after the first, sees the
	// decision.
	err = s.Tx(ctx, func(ctx context.Context) error {
		locked, err := s.LockApproval(ctx, "a1")
		if err != nil {
			return err
		}
		if err := locked.Begin(false, "u1", "no", now); err != nil {
			return err
		}
		return s.SaveApproval(ctx, locked)
	})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := s.Approval(ctx, "a1")
	if again.State != plugin.ApprovalDenied || again.Begin(true, "u1", "", now) == nil {
		t.Fatalf("after denial: %+v", again)
	}
	expired, err := s.ExpiredApprovals(ctx, now.Add(2*time.Hour), 10)
	if err != nil || len(expired) != 0 {
		t.Fatalf("a decided approval expired: %v %v", expired, err)
	}
	if err := s.DeleteApprovals(ctx, "i1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approval(ctx, "a1"); !errors.Is(err, plugin.ErrNotFound) {
		t.Fatalf("deleted approval: %v", err)
	}
}

// A credential and a call lock for the transaction that reads them, and
// running approvals left behind come back as stale.
func TestLocksAndStaleApprovals(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.AddVersion(ctx, plugin.Version{PluginID: "demo", Version: "1.0.0", Review: plugin.Approved, Manifest: manifest("demo", "1.0.0"), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveInstall(ctx, plugin.NewInstall("i1", "app", plugin.UserScope, "u1", "demo", "1.0.0", nil, true, "u1", now)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCredential(ctx, "i1", plugin.OAuthName, "sealed-1"); err != nil {
		t.Fatal(err)
	}

	// While one transaction holds a lock, another cannot take it.
	for name, lock := range map[string]func(ctx context.Context) error{
		"credential": func(ctx context.Context) error {
			v, err := s.LockCredential(ctx, "i1", plugin.OAuthName)
			if err == nil && v != "sealed-1" {
				t.Errorf("LockCredential: %q", v)
			}
			return err
		},
		"call": func(ctx context.Context) error {
			return s.LockCall(ctx, plugins.ApprovalKey{App: "app", InstallID: "i1", InstallRevision: 1, Caller: "machine_1", Digest: "d1"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := s.Tx(ctx, func(tx context.Context) error {
				if err := lock(tx); err != nil {
					return err
				}
				wait, cancel := context.WithTimeout(ctx, 300*time.Millisecond) // separate from the first transaction
				defer cancel()
				errc := make(chan error, 1)
				go func() { errc <- s.Tx(wait, lock) }()
				if err := <-errc; err == nil {
					t.Error("a second transaction took the lock")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Tx(ctx, lock); err != nil {
				t.Fatalf("the lock after the first transaction: %v", err)
			}
		})
	}
	if err := s.Tx(ctx, func(ctx context.Context) error {
		_, err := s.LockCredential(ctx, "i1", "missing")
		return err
	}); !errors.Is(err, plugin.ErrNotFound) {
		t.Fatalf("a missing credential: %v", err)
	}

	a := plugin.NewApproval("a1", plugin.Approval{
		App: "app", InstallID: "i1", PluginID: "demo", Tool: "wipe", Call: json.RawMessage(`{}`), Digest: "d1", Caller: "machine_1", Owner: "u1",
	}, json.RawMessage(`{}`), now.Add(-time.Hour), 2*time.Hour)
	if err := a.Begin(true, "u1", "", now.Add(-20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveApproval(ctx, a); err != nil {
		t.Fatal(err)
	}
	if stale, err := s.StaleApprovals(ctx, now.Add(-10*time.Minute), 10); err != nil || len(stale) != 1 || stale[0].ID() != "a1" {
		t.Fatalf("StaleApprovals: %v %v", stale, err)
	}
	if stale, err := s.StaleApprovals(ctx, now.Add(-30*time.Minute), 10); err != nil || len(stale) != 0 {
		t.Fatalf("StaleApprovals before the run: %v %v", stale, err)
	}
}
