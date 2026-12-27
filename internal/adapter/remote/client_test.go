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

// Resource content must survive the conversion to Dock's JSON text fallback.
func TestResourceContent(t *testing.T) {
	t.Parallel()
	blocks := []json.RawMessage{
		json.RawMessage(`{"type":"resource_link","uri":"file:///notes","name":"notes","size":42}`),
		json.RawMessage(`{"type":"resource","resource":{"uri":"file:///notes","text":"hello","mimeType":"text/plain"}}`),
		json.RawMessage(`{"type":"custom","data":{"field":true}}`),
	}
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     *int64
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result := map[string]any{"protocolVersion": ProtocolVersion}
		if req.Method == "tools/call" {
			result = map[string]any{"content": blocks}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
	}))
	client := New(srv.Client(), "test")
	target := plugins.Target{Manifest: &plugin.Manifest{Server: &plugin.Server{URL: srv.URL + "/mcp"}}}
	res, err := client.Call(t.Context(), target, "notes", nil)
	if err != nil || len(res.Content) != len(blocks) {
		t.Fatalf("Call: %+v, %v", res, err)
	}
	for i, b := range blocks {
		if got := res.Content[i].Text; got != string(b) {
			t.Errorf("block %d: %q, want %s", i, got, b)
		}
	}
}
