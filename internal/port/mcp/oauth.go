package mcp

import (
	"io"
	"net/http"

	"github.com/luminyra/berth/internal/application/plugins"
)

// Callback is the redirect URI of remote plugins' OAuth sign-ins:
// GET /oauth/callback?state=...&code=... It sends the browser back to the
// app's return URL, with berth_install and berth_auth (confirm, denied or
// expired) added. With confirm comes a berth_ticket, with which the app
// finishes the sign-in as the user who is signed in to it. Without an app
// to return to, it shows a short page.
type Callback struct{ Plugins *plugins.Service }

const failed = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Sign-in</title><body style="font:16px system-ui;margin:3em auto;max-width:28em;text-align:center"><p>The sign-in did not complete.</p><p>You can close this window.</p>`

func (c Callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, _ := c.Plugins.ReturnAuthorization(r.Context(), q.Get("state"), q.Get("code"), q.Get("error"))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if back != nil {
		// Return only the validated location, without an HTML copy of its query.
		w.Header().Set("Location", back.String())
		w.WriteHeader(http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = io.WriteString(w, failed)
}
