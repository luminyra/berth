// Package mcp serves the agents' MCP endpoints over Streamable HTTP: /mcp,
// with every tool of the caller's installs named plugin__tool, and
// /mcp/plugins/{plugin}, with one plugin's tools under their own names. Beside
// them, under /v1/machine, are the agents' approvals and content plugins.
// Callers authenticate with ward: a user's access token, or a machine's,
// such as an AI agent's, which acts for its owner.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/seal"
	ward "github.com/luminyra/ward/sdk/go"
)

// Handler serves the MCP endpoints.
type Handler struct {
	Plugins  *plugins.Service
	Verifier *ward.Verifier
	// Apps are the apps berth serves.
	Apps []string
	// Caller checks enrollment and finds the caller of a Ward identity.
	Caller func(ctx context.Context, id ward.Identity) (plugins.Caller, error)
	Logger *slog.Logger
}

// Routes returns the handler's routes, for an http.ServeMux.
func (h Handler) Routes() map[string]http.Handler {
	serve := seal.Authenticated(h.Verifier, `Bearer realm="berth"`, http.HandlerFunc(h.serve))
	receipt := seal.Authenticated(h.Verifier, `Bearer realm="berth"`, http.HandlerFunc(h.receipt))
	return map[string]http.Handler{
		"GET /v1/machine/contents":            seal.Authenticated(h.Verifier, `Bearer realm="berth"`, http.HandlerFunc(h.contents)),
		"GET /v1/machine/contents/{plugin}":   seal.Authenticated(h.Verifier, `Bearer realm="berth"`, http.HandlerFunc(h.content)),
		"GET /v1/machine/approvals/{ticket}":  receipt,
		"POST /v1/machine/approvals/{ticket}": receipt,
		"/mcp":                                serve,
		"/mcp/plugins/{plugin}":               serve,
	}
}

func (h Handler) serve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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
	if before, ok0 := strings.CutSuffix(r.URL.Path, "/"); ok0 {
		r.URL.Path = before
	}
	srv.ServeHTTP(w, r)
}

// machine returns the machine that calls, for the routes of machines alone,
// or answers that there is nothing.
func (h Handler) machine(w http.ResponseWriter, r *http.Request) (plugins.Caller, bool) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := ward.FromContext(r.Context())
	if !ok || !id.IsMachine() || !slices.Contains(h.Apps, id.AppID) {
		http.NotFound(w, r)
		return plugins.Caller{}, false
	}
	c, err := h.Caller(r.Context(), id)
	if err != nil || c.Agent != id.UserID || c.App != id.AppID {
		http.NotFound(w, r)
		return plugins.Caller{}, false
	}
	return c, true
}

// receipt reads or withdraws a single ticket without reissuing tools/call. Neither a
// user's session nor another machine can retrieve the caller's result.
func (h Handler) receipt(w http.ResponseWriter, r *http.Request) {
	c, ok := h.machine(w, r)
	if !ok {
		return
	}
	ticket := r.PathValue("ticket")
	var reply plugins.Receipt
	var err error
	if r.Method == http.MethodPost {
		// Go's ServeMux wildcards occupy a full segment.
		ticket, ok = strings.CutSuffix(ticket, ":cancel")
		if !ok || ticket == "" {
			http.NotFound(w, r)
			return
		}
		reply, err = h.Plugins.CancelApproval(r.Context(), c, ticket)
	} else {
		reply, err = h.Plugins.Receipt(r.Context(), c, ticket)
	}
	switch {
	case errors.Is(err, plugin.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, plugin.ErrDecided):
		http.Error(w, "approval no longer pending", http.StatusConflict)
		return
	case err != nil:
		h.Logger.ErrorContext(r.Context(), "machine approval", "error", err)
		http.Error(w, "approval unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(reply); err != nil {
		h.Logger.WarnContext(r.Context(), "write approval receipt", "error", err)
	}
}
