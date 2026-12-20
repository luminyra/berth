package remote

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

// A server that never answers the session's DELETE holds a call's result
// back for a few seconds at most, not for the client's whole timeout.
func TestCloseIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hang := make(chan struct{})
		defer close(hang)
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				select {
				case <-hang:
				case <-r.Context().Done():
				}
				return
			}
			var req struct {
				ID     *int64 `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Mcp-Session-Id", "s1")
			w.Header().Set("Content-Type", "application/json")
			if req.ID == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			result := map[string]any{"protocolVersion": ProtocolVersion}
			if req.Method == "tools/call" {
				result = map[string]any{"content": []map[string]any{{"type": "text", "text": "hi"}}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		}))
		h := srv.Client()
		h.Timeout = 2 * time.Minute
		c := New(h, "test")
		target := plugins.Target{Manifest: &plugin.Manifest{Server: &plugin.Server{URL: srv.URL + "/mcp"}}}
		start := time.Now()
		res, err := c.Call(t.Context(), target, "greet", nil)
		if err != nil || len(res.Content) != 1 || res.Content[0].Text != "hi" {
			t.Fatalf("Call: %+v, %v", res, err)
		}
		if d := time.Since(start); d > closeTimeout+time.Second {
			t.Fatalf("the call took %v", d)
		}
	})
}
