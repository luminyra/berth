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

// Capture exactly what OpenPage would hand to the signer.
type pageIssuer struct {
	grant plugins.PageGrant
	count int
}

func (p *pageIssuer) Mint(_ context.Context, grant plugins.PageGrant) (string, time.Time, error) {
	p.grant = grant
	p.count++
	return "token", time.Now().Add(time.Minute), nil
}

func TestBridgeRechecksPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want error
	}{
		{"rejected", plugin.ErrNotApproved},
		{"disabled", plugin.ErrDisabledInstall},
		{"blocked", plugin.ErrNotAllowed},
		{"upgraded", plugin.ErrNotFound},
		{"missing page", plugin.ErrNotFound},
		{"unversioned grant", plugin.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newFixture(t)
			var issuer pageIssuer
			s, err := plugins.New(plugins.Options{
				Store: f.store, Blobs: blobs.Dir(t.TempDir()), Sealer: noSeal{}, Runtime: &f.runtime,
				IDs: ids.V7{}, Pages: &issuer, Apps: map[string]plugins.AppPolicy{user.App: {Open: true, DefaultPermission: plugin.Allow}},
			})
			if err != nil {
				t.Fatal(err)
			}
			// Both versions deliberately expose the same page and tool names.
			for _, version := range []string{"1.0.0", "2.0.0"} {
				m := &plugin.Manifest{ID: "demo", Name: "Demo", Runtime: plugin.Hosted, Version: version,
					Pages: []plugin.Page{{ID: "home", File: "ui/home.html"}}, Tools: []plugin.Tool{{Name: "echo"}}}
				if err := f.store.AddVersion(ctx, plugin.Version{
					PluginID: m.ID, Version: version, Review: plugin.Approved, Manifest: m, CreatedAt: time.Now(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			in := plugin.NewInstall("i-demo", user.App, plugin.UserScope, user.User, "demo", "1.0.0", nil, true, user.User, time.Now())
			if err := f.store.SaveInstall(ctx, in); err != nil {
				t.Fatal(err)
			}
			if _, err := s.OpenPage(ctx, user, in.ID(), "home"); err != nil || issuer.grant.Version != in.Version {
				t.Fatalf("initial grant: %+v, %v", issuer.grant, err)
			}
			b := plugins.Bridge{PageGrant: issuer.grant}
			if _, err := s.SetBridgeOptions(ctx, b, map[string]any{"theme": "light"}); err != nil {
				t.Fatal(err)
			}
			if opts, err := s.BridgeOptions(ctx, b); err != nil || opts["theme"] != "light" {
				t.Fatalf("initial options: %v, %v", opts, err)
			}
			if _, err := s.BridgeCall(ctx, b, "echo", nil); err != nil || f.runtime.calls.Load() != 1 {
				t.Fatalf("initial call: %v", err)
			}

			switch tc.name {
			case "rejected":
				_, err = s.Review(ctx, in.PluginID, in.Version, plugin.Rejected, "")
			case "disabled":
				_, err = s.UpdateInstall(ctx, plugins.UpdateRequest{Caller: user, InstallID: in.ID(), Change: plugin.Change{Enabled: new(false)}})
			case "blocked":
				_, err = s.SetAppPlugin(ctx, plugin.AppPlugin{App: user.App, PluginID: in.PluginID, Allowed: false})
			case "upgraded":
				_, err = s.UpdateInstall(ctx, plugins.UpdateRequest{Caller: user, InstallID: in.ID(), Change: plugin.Change{Version: new("2.0.0")}})
			case "missing page":
				b.PageID = "gone"
			case "unversioned grant":
				b.Version = ""
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.BridgeCall(ctx, b, "echo", nil); !errors.Is(err, tc.want) || f.runtime.calls.Load() != 1 {
				t.Errorf("old grant called tool: %v, calls=%d", err, f.runtime.calls.Load())
			}
			if _, err := s.BridgeOptions(ctx, b); !errors.Is(err, tc.want) {
				t.Errorf("old grant read options: %v", err)
			}
			if _, err := s.SetBridgeOptions(ctx, b, map[string]any{"theme": "dark"}); !errors.Is(err, tc.want) {
				t.Errorf("old grant changed options: %v", err)
			}
			if saved, err := f.store.Install(ctx, in.ID()); err != nil || saved.Options["theme"] != "light" {
				t.Fatalf("persisted options changed: %+v, %v", saved, err)
			}
			_, err = s.OpenPage(ctx, user, in.ID(), b.PageID)
			if tc.name == "upgraded" || tc.name == "unversioned grant" {
				if err != nil || issuer.count != 2 || issuer.grant.Version == b.Version {
					t.Fatalf("replacement grant: %+v, %v", issuer.grant, err)
				}
				if _, err := s.BridgeCall(ctx, plugins.Bridge{PageGrant: issuer.grant}, "echo", nil); err != nil {
					t.Fatalf("replacement page: %v", err)
				}
			} else if !errors.Is(err, tc.want) || issuer.count != 1 {
				t.Fatalf("unexpected new grant: minted=%d, %v", issuer.count, err)
			}
		})
	}
}
