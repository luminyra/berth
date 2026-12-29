package pages

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/berth/internal/domain/plugin"
)

type files map[string]string

func (f files) PageFileOf(_ context.Context, id, version, name string) (string, error) {
	key := id + "/" + version + "/" + name
	if _, ok := f[key]; !ok {
		return "", plugin.ErrNotFound
	}
	return key, nil
}

func (f files) Blob(_ context.Context, key string) (io.ReadCloser, string, error) {
	return io.NopCloser(strings.NewReader(f[key])), "text/html", nil
}

func serve(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return w
}

func TestHandler(t *testing.T) {
	h := Handler{Files: files{"notes/1.0.0/page/index.html": "<p>hi"}, Origin: "https://pages.test", API: "https://berth.test", FrameAncestors: []string{"https://app.test"}}

	w := serve(t, h, "GET", "/v/notes/1.0.0/page/index.html")
	csp := w.Header().Get("Content-Security-Policy")
	if w.Code != http.StatusOK || w.Body.String() != "<p>hi" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("page: %d %q %q", w.Code, w.Header(), w.Body)
	}
	for _, want := range []string{
		"sandbox allow-scripts", "script-src https://pages.test/v/notes/1.0.0/", "connect-src https://berth.test/v1/bridge/",
		"frame-ancestors https://app.test", "default-src 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("policy %q lacks %q", csp, want)
		}
	}
	if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Error("a version's file is not immutable")
	}

	for _, path := range []string{"/v/notes/1.0.0/_berth/bridge.js", "/v/notes/1.0.0/page/_magpie/bridge.js"} {
		if w := serve(t, h, "GET", path); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "window.berth") {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/v/notes/1.0.0/missing.html", "/v/notes/../x/index.html", "/v/NOTES/1.0.0/a", "/v/notes/1.0.0/", "/other"} {
		if w := serve(t, h, "GET", path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := serve(t, h, "POST", "/v/notes/1.0.0/page/index.html"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
	// Without app origins, no one frames pages: a native webview loads
	// them on top.
	h.FrameAncestors = nil
	if csp := serve(t, h, "GET", "/v/notes/1.0.0/page/index.html").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("policy %q", csp)
	}
}

func TestCORS(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := CORS(next)
	r := httptest.NewRequestWithContext(t.Context(), "OPTIONS", "/v1/bridge/options", nil)
	r.Header.Set("Origin", "null")
	r.Header.Set("Access-Control-Request-Method", "PUT")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Code != http.StatusNoContent {
		t.Fatalf("preflight: %d %v", w.Code, w.Header())
	}
	for _, tc := range []struct {
		path   string
		status int
		origin string
	}{
		{"/v1/bridge/options", http.StatusNoContent, "*"},
		{"/v1/bridgeX/options", http.StatusOK, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodOptions, tc.path, nil))
		if w.Code != tc.status || w.Header().Get("Access-Control-Allow-Origin") != tc.origin {
			t.Fatalf("OPTIONS %s: %d %v", tc.path, w.Code, w.Header())
		}
	}
	// Other routes keep the gateway's own policy.
	r = httptest.NewRequestWithContext(t.Context(), "GET", "/v1/installs", nil)
	r.Header.Set("Origin", "https://evil.test")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("installs: %v", w.Header())
	}
}
