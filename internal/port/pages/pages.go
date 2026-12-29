// Package pages serves plugin pages from their own origin, apart from
// berth's API and the app: each version's files under
// /v/{plugin}/{version}/, immutable, with a policy that sandboxes the page,
// lets it load only its version's files and reach only berth's bridge, and
// lets only the apps' origins frame it. The bridge script is served beside
// every page, as _berth/bridge.js and, for magpie's pages,
// _magpie/bridge.js.
package pages

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/trans"
)

// BridgeJS is the page's side of the bridge.
//
//go:embed bridge.js
var BridgeJS []byte

// Files finds and reads page files.
type Files interface {
	PageFileOf(ctx context.Context, pluginID, version, name string) (string, error)
	Blob(ctx context.Context, key string) (io.ReadCloser, string, error)
}

// Handler serves pages.
type Handler struct {
	Files Files
	// Origin is the pages origin, such as https://pages.berth.example, for
	// the policy's sources.
	Origin string
	// API is berth's API origin, which pages' bridges call.
	API string
	// FrameAncestors are the origins that may show pages, the apps'.
	FrameAncestors []string
}

// ServeHTTP serves GET /v/{plugin}/{version}/{path...}.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v/")
	parts := strings.SplitN(rest, "/", 3)
	if !ok || len(parts) != 3 || !plugin.ValidID(parts[0]) || !plugin.ValidVersion(parts[1]) || parts[2] == "" {
		http.NotFound(w, r)
		return
	}
	id, version, name := parts[0], parts[1], parts[2]
	hd := w.Header()
	hd.Set("Content-Security-Policy", h.policy(id, version))
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if name == "_berth/bridge.js" || name == "_magpie/bridge.js" || strings.HasSuffix(name, "/_berth/bridge.js") || strings.HasSuffix(name, "/_magpie/bridge.js") {
		hd.Set("Content-Type", "text/javascript; charset=utf-8")
		hd.Set("Cache-Control", "no-cache")
		_, _ = w.Write(BridgeJS)
		return
	}
	key, err := h.Files.PageFileOf(r.Context(), id, version, name)
	if err != nil {
		if errors.Is(err, plugin.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	body, ct, err := h.Files.Blob(r.Context(), key)
	if err != nil {
		if errors.Is(err, plugin.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = body.Close() }()
	if strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "charset") {
		ct += "; charset=utf-8"
	}
	hd.Set("Content-Type", ct)
	// a version's files never change
	hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, body)
}

// policy is a page's Content-Security-Policy.
func (h Handler) policy(id, version string) string {
	own := strings.TrimSuffix(h.Origin, "/") + "/v/" + id + "/" + url.PathEscape(version) + "/"
	ancestors := "'none'"
	if len(h.FrameAncestors) > 0 {
		ancestors = strings.Join(h.FrameAncestors, " ")
	}
	connect := "'none'"
	if h.API != "" {
		connect = strings.TrimSuffix(h.API, "/") + "/v1/bridge/"
	}
	return strings.Join([]string{
		"sandbox allow-scripts allow-forms allow-popups",
		"default-src 'none'",
		"script-src " + own,
		"style-src " + own + " 'unsafe-inline'",
		"img-src " + own + " data: blob:",
		"font-src " + own + " data:",
		"media-src " + own,
		"connect-src " + connect,
		"frame-src 'none'",
		"worker-src 'none'",
		"object-src 'none'",
		"form-action 'none'",
		"base-uri 'none'",
		"frame-ancestors " + ancestors,
	}, "; ")
}

// CORS lets pages, whose sandboxed origin is opaque ("null"), call the
// bridge's routes: berth's API answers them for any origin, without
// credentials, since every call carries its bridge token.
func CORS(next http.Handler) http.Handler {
	return trans.PathPrefix("/v1/bridge/", bridgeCORS)(next)
}

func bridgeCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
