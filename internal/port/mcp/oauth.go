package mcp

import (
	"html/template"
	"net/http"

	"github.com/luminyra/berth/internal/application/plugins"
)

// Callback is the redirect URI of remote plugins' OAuth sign-ins:
// GET /oauth/callback?state=...&code=... It finishes the sign-in and sends
// the browser back to the app's return URL, with berth_install and
// berth_auth (ok, denied, expired or failed) added, or shows a short page
// when the sign-in named none.
type Callback struct{ Plugins *plugins.Service }

var done = template.Must(template.New("done").Parse(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>{{.}}</title><body style="font:16px system-ui;margin:3em auto;max-width:28em;text-align:center"><p>{{.}}</p><p>You can close this window.</p>`))

func (c Callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := c.Plugins.CompleteAuthorization(r.Context(), q.Get("state"), q.Get("code"), q.Get("error"))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if back != nil {
		// Return only the validated location, without an HTML copy of its query.
		w.Header().Set("Location", back.String())
		w.WriteHeader(http.StatusFound)
		return
	}
	msg := "Signed in."
	status := http.StatusOK
	if err != nil {
		msg, status = "The sign-in did not complete.", http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	_ = done.Execute(w, msg)
}
