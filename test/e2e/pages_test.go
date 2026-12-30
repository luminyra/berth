//go:build integration

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
	"github.com/luminyra/hail"
)

func get(t *testing.T, url string) (int, http.Header, string) {
	t.Helper()
	res, err := http.DefaultClient.Do(request(t, http.MethodGet, url, nil))
	if err != nil {
		t.Fatal(err)
	}
	b, err := readBody(res)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// A user opens a hosted plugin's page: berth serves its files from the
// pages origin under a strict policy, with the bridge script, and the
// page's bridge token calls the plugin's tools and options as the user,
// and nothing else.
func TestPageAndBridge(t *testing.T) {
	e := startHosted(t)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	agentToken := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})
	tgz := testkit.Pack(t, filepath.Join(testkit.Root(), "testdata", "notes"))
	e.call("POST", "/v1/admin/plugins:import", e.operator, map[string]any{
		"pluginId": "notes", "tarball": base64.StdEncoding.EncodeToString(tgz), "integrity": plugin.Integrity(tgz), "approve": true,
	}, 200, nil)
	var in install
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "notes", "scope": "SCOPE_USER"}, 200, &in)

	// An agent opens no pages.
	e.call("POST", "/v1/installs/"+in.ID+"/pages/main:open", agentToken, map[string]any{}, 403, nil)
	var opened struct {
		URL       string `json:"url"`
		Token     string `json:"token"`
		BridgeURL string `json:"bridgeUrl"`
	}
	e.call("POST", "/v1/installs/"+in.ID+"/pages/main:open", userToken, map[string]any{}, 200, &opened)
	if !strings.HasPrefix(opened.URL, e.pages+"/v/notes/1.0.0/") || opened.Token == "" || opened.BridgeURL != e.api+"/v1/bridge" {
		t.Fatalf("opened %+v", opened)
	}

	status, header, body := get(t, opened.URL)
	csp := header.Get("Content-Security-Policy")
	if status != http.StatusOK || !strings.Contains(body, "_magpie/bridge.js") || !strings.Contains(csp, "sandbox allow-scripts") ||
		!strings.Contains(csp, "connect-src "+e.api+"/v1/bridge/") {
		t.Fatalf("page: %d %q %s", status, csp, body)
	}
	if status, _, body := get(t, e.pages+"/v/notes/1.0.0/_magpie/bridge.js"); status != http.StatusOK || !strings.Contains(body, "window.magpie") {
		t.Fatalf("bridge.js: %d", status)
	}
	if status, _, _ := get(t, e.pages+"/v/notes/1.0.0/package.json"); status != http.StatusNotFound {
		t.Fatalf("package.json served: %d", status)
	}
	if status, _, _ := get(t, e.pages+"/v/notes/1.0.0/../calc/0.1.0/index.mjs"); status == http.StatusOK {
		t.Fatal("a path outside the package was served")
	}

	// The bridge: options, then a tool that reads them.
	var options struct {
		Values map[string]any `json:"values"`
	}
	e.call("GET", "/v1/bridge/options", opened.Token, nil, 200, &options)
	if options.Values["greeting"] != "hello" {
		t.Fatalf("options %+v", options)
	}
	e.call("PUT", "/v1/bridge/options", opened.Token, map[string]any{"values": map[string]any{"greeting": "ahoy"}}, 200, &options)
	var called struct {
		Text    string `json:"text"`
		IsError bool   `json:"isError"`
	}
	e.call("POST", "/v1/bridge/tools/greet:call", opened.Token, map[string]any{"arguments": map[string]any{"name": "Ada"}}, 200, &called)
	if called.Text != "ahoy, Ada" || called.IsError {
		t.Fatalf("bridge call: %+v", called)
	}
	// The bridge token is not a user's: it lists no installs.
	e.call("GET", "/v1/installs", opened.Token, nil, 403, nil)
	// The user's token is not a page's.
	e.call("GET", "/v1/bridge/options", userToken, nil, 403, nil)
	// The bridge answers browsers from any origin, for pages on theirs.
	req := request(t, http.MethodOptions, e.api+"/v1/bridge/tools/greet:call", nil)
	req.Header.Set("Origin", e.pages)
	req.Header.Set("Access-Control-Request-Method", "POST")
	pre, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := pre.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if pre.Header.Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("preflight: %d %v", pre.StatusCode, pre.Header)
	}
}

// The app's backend publishes an event: berth signs it to the remote
// plugins its users installed that subscribe, and tells the backend of
// installs.
func TestEventsReachHooks(t *testing.T) {
	e := start(t)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	remoteURL, _ := remoteServer(t)
	secret := hail.NewSecret()
	received := make(chan *http.Request, 4)
	bodies := make(chan []byte, 4)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := hail.Verify(r.Header, b, secret); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		received <- r
		bodies <- b
	}))
	t.Cleanup(hook.Close)
	manifest := mustJSON(t, map[string]any{
		"name": "Demo", "version": "1.0.0", "url": remoteURL,
		"hooks": map[string]any{"url": hook.URL, "secret": secret.Encode(), "events": []string{"message.*"}},
	})
	e.call("POST", "/v1/admin/plugins:addRemote", e.operator, map[string]any{"pluginId": "demo", "version": "1.0.0", "manifestJson": string(manifest), "approve": true}, 200, nil)
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "demo", "scope": "SCOPE_USER"}, 200, nil)

	var published struct {
		Queued int    `json:"queued"`
		ID     string `json:"id"`
	}
	e.call("POST", "/v1/admin/app/events", e.admin, map[string]any{"type": "message.created", "userIds": []string{user}, "dataJson": `{"text":"hi"}`}, 200, &published)
	if published.Queued != 1 || published.ID == "" {
		t.Fatalf("published %+v", published)
	}
	// An event no plugin takes queues nothing.
	e.call("POST", "/v1/admin/app/events", e.admin, map[string]any{"type": "file.created", "userIds": []string{user}}, 200, &published)
	if published.Queued != 0 {
		t.Fatalf("published %+v", published)
	}
	select {
	case r := <-received:
		var body struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(<-bodies, &body); err != nil {
			t.Fatal(err)
		}
		if r.Header.Get("webhook-id") == "" || !strings.Contains(string(body.Data), "hi") {
			t.Fatalf("hook got %v %+v", r.Header, body)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the hook got nothing")
	}
}
