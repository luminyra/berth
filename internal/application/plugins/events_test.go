//go:build integration

package plugins_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
)

// A retry may arrive after the install or the app's policy changed.
func TestHostedDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	for _, id := range []string{"ok", "disabled", "blocked", "uninstalled", "rejected", "upgraded"} {
		f.add(t, id)
	}
	v := &plugin.Manifest{ID: "upgraded", Name: "upgraded", Runtime: plugin.Hosted, Version: "2", Events: []string{"invoice.paid"}}
	if err := f.store.AddVersion(ctx, plugin.Version{PluginID: v.ID, Version: v.Version, Review: plugin.Approved, Manifest: v, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	load := func(id string) *plugin.Install {
		t.Helper()
		in, err := f.store.Install(ctx, "i-"+id)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	disabled, upgraded := load("disabled"), load("upgraded")
	disabled.Enabled = false
	upgraded.Version = "2"
	for _, err := range []error{
		f.store.SaveInstall(ctx, disabled),
		f.store.SaveInstall(ctx, upgraded),
		f.store.SaveAppPlugin(ctx, plugin.AppPlugin{App: "app", PluginID: "blocked"}),
		f.store.DeleteInstall(ctx, load("uninstalled")),
		f.store.SetReview(ctx, "rejected", "1.0.0", plugin.Rejected, ""),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	payload := json.RawMessage(`{"id":"event-1","app_id":"app","users":["u1"],"type":"message.created"}`)
	for _, id := range []string{"disabled", "blocked", "uninstalled", "rejected", "upgraded"} {
		if err := f.service.DeliverHosted(ctx, "i-"+id, payload); err != nil || f.events.Load() != 0 {
			t.Fatalf("%s: count=%d, err=%v", id, f.events.Load(), err)
		}
	}
	if err := f.service.DeliverHosted(ctx, "i-ok", payload); err != nil || f.events.Load() != 1 {
		t.Fatalf("allowed: count=%d, err=%v", f.events.Load(), err)
	}
}
