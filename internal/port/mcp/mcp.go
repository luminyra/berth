// Package mcp serves the agents' MCP endpoints over Streamable HTTP: /mcp,
// with every tool of the caller's installs named plugin__tool, and
// /mcp/plugins/{plugin}, with one plugin's tools under their own names.
// Callers authenticate with ward: a user's access token, or a machine's,
// such as an AI agent's, which acts for its owner.
package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/seal"
	ward "github.com/luminyra/ward/sdk"
)

// Handler serves the MCP endpoints.
type Handler struct {
	Plugins  *plugins.Service
	Verifier *ward.Verifier
	// Apps are the apps berth serves.
	Apps []string
	// Caller finds the caller of a ward identity.
	Caller func(ctx context.Context, id ward.Identity) (plugins.Caller, error)
	Logger *slog.Logger
}

// Routes returns the handler's routes, for an http.ServeMux.
func (h Handler) Routes() map[string]http.Handler {
	return map[string]http.Handler{
		"/mcp":                  http.HandlerFunc(h.serve),
		"/mcp/plugins/{plugin}": http.HandlerFunc(h.serve),
	}
}

func (h Handler) serve(w http.ResponseWriter, r *http.Request) {
	ctx, err := h.Verifier.AuthenticateRequest(r)
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, seal.ErrKeysUnavailable) {
			status = http.StatusServiceUnavailable
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer realm="berth"`)
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	id, ok := ward.FromContext(ctx)
	if !ok || !slices.Contains(h.Apps, id.AppID) {
		http.Error(w, "the token is for no app that berth serves", http.StatusForbidden)
		return
	}
	c, err := h.Caller(ctx, id)
	if err != nil || c.User == "" && c.Org == "" {
		http.Error(w, "the caller has no owner whose plugins it could use", http.StatusForbidden)
		return
	}
	pluginID := r.PathValue("plugin")
	if pluginID != "" && !plugin.ValidID(pluginID) {
		http.NotFound(w, r)
		return
	}
	srv, err := h.Plugins.Server(ctx, c, pluginID)
	if err != nil {
		h.Logger.ErrorContext(ctx, "mcp server", slog.Any("error", err))
		http.Error(w, "the plugins could not be loaded", http.StatusServiceUnavailable)
		return
	}
	// dock reads the principal it was built with; the request carries the
	// authenticated context.
	r = r.WithContext(ctx)
	if strings.HasSuffix(r.URL.Path, "/") {
		r.URL.Path = strings.TrimSuffix(r.URL.Path, "/")
	}
	srv.ServeHTTP(w, r)
}
