//go:build integration

package e2e

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
)

// A real process cell refuses the first attempt. The queue must retry the
// same event before delivering the next one to that install.
func TestHostedEvents(t *testing.T) {
	e := startHosted(t)
	token := e.ward.token(t, user, map[string]any{"sid": "s1"})
	importPackage := func(id, dir string, want int) {
		t.Helper()
		tgz := testkit.Pack(t, dir)
		e.call("POST", "/v1/admin/plugins:import", e.operator, map[string]any{
			"pluginId": id, "tarball": base64.StdEncoding.EncodeToString(tgz), "integrity": plugin.Integrity(tgz), "approve": true,
		}, want, nil)
	}
	importPackage("signals", filepath.Join(testkit.Root(), "testdata", "signals"), 200)
	var in install
	e.call("POST", "/v1/installs", token, map[string]any{"pluginId": "signals", "scope": "SCOPE_USER"}, 200, &in)
	publish := func(id, typ, owner string, want int) {
		t.Helper()
		var response struct {
			Queued int    `json:"queued"`
			ID     string `json:"id"`
		}
		e.call("POST", "/v1/admin/app/events", e.admin, map[string]any{
			"id": id, "type": typ, "userIds": []string{owner},
			"dataJson": string(mustJSON(t, map[string]any{"text": "hello", "retry": id == "first"})),
		}, 200, &response)
		if response.Queued != want || response.ID != id {
			t.Fatalf("%s: %+v, want %d", id, response, want)
		}
	}
	publish("other", "invoice.failed", user, 0)
	publish("wrong-owner", "invoice.paid", "someone-else", 0)
	publish("first", "message.created", user, 1)
	publish("second", "invoice.paid", user, 1)
	// Each probe is a real tool call. Poll below the default 120 calls
	// per minute so even a slow retry cannot exhaust the caller's burst.
	for deadline := time.Now().Add(25 * time.Second); ; time.Sleep(time.Second) {
		got := e.callTool("/mcp", token, "signals__attempts", map[string]any{})
		if got.text() == "first,first,second" {
			break
		}
		if got.IsError || time.Now().After(deadline) {
			t.Fatalf("delivery order and retry: %q", got.text())
		}
	}
	e.call("PATCH", "/v1/installs/"+in.ID, token, map[string]any{"enabled": false}, 200, nil)
	publish("disabled", "message.created", user, 0)
	e.call("DELETE", "/v1/installs/"+in.ID, token, nil, 200, nil)
	publish("removed", "message.created", user, 0)

	// Event-only packages are accepted only with a matching server hook.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"listener","version":"1","berth":{"events":["message.*"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	importPackage("listener", dir, 400)
	if err := os.WriteFile(filepath.Join(dir, "index.mjs"), []byte("export const Listener = async () => ({ async event() {} })"), 0o600); err != nil {
		t.Fatal(err)
	}
	importPackage("listener", dir, 200)

	// A registry may label the same event-only package explicitly. Sync
	// must still inspect it and hold it for review before installation.
	tgz := testkit.Pack(t, dir)
	mux := http.NewServeMux()
	registry := mustJSON(t, map[string]any{"version": 1, "plugins": []map[string]string{{
		"id": "subscriber", "package": "listener", "kind": "events", "version": "1",
		"tarball": "listener.tgz", "integrity": plugin.Integrity(tgz),
	}}})
	mux.HandleFunc("GET /registry.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(registry) })
	mux.HandleFunc("GET /listener.tgz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tgz) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	var source struct{ ID string }
	e.call("POST", "/v1/admin/sources", e.operator, map[string]any{"url": server.URL + "/registry.json"}, 200, &source)
	var synced struct{ Added, Skipped []string }
	e.call("POST", "/v1/admin/sources/"+source.ID+":sync", e.operator, map[string]any{}, 200, &synced)
	if len(synced.Added) != 1 || synced.Added[0] != "subscriber@1" || len(synced.Skipped) != 0 {
		t.Fatalf("event package sync: %+v", synced)
	}
	e.call("POST", "/v1/admin/plugins/subscriber/versions/1:review", e.operator, map[string]any{"review": "REVIEW_APPROVED"}, 200, nil)
	e.call("POST", "/v1/installs", token, map[string]any{"pluginId": "subscriber", "scope": "SCOPE_USER"}, 200, nil)
	publish("registered", "message.created", user, 1)
}
