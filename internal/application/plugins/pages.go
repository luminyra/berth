package plugins

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
)

// OpenedPage is a page ready to load.
type OpenedPage struct {
	URL         string
	Token       string
	BridgeURL   string
	Expires     time.Time
	Permissions []string
	Options     map[string]any
}

// OpenPage returns the URL of a page of an install and the bridge token
// the host app hands it. Agents open no pages.
func (s *Service) OpenPage(ctx context.Context, c Caller, installID, pageID string) (OpenedPage, error) {
	if c.Agent != "" || c.User == "" {
		return OpenedPage{}, errs.Wrap(plugin.ErrForbidden, "agents open no pages")
	}
	if s.o.Pages == nil {
		return OpenedPage{}, errs.Wrap(plugin.ErrUnsupported, "pages are not configured")
	}
	in, err := s.readable(ctx, c, installID)
	if err != nil {
		return OpenedPage{}, err
	}
	if !in.Enabled {
		return OpenedPage{}, plugin.ErrDisabledInstall
	}
	if ok, err := s.allowed(ctx, c.App, in.PluginID); err != nil || !ok {
		return OpenedPage{}, cmpErr(err, plugin.ErrNotAllowed)
	}
	v, err := s.o.Store.Version(ctx, in.PluginID, in.Version)
	if err != nil {
		return OpenedPage{}, err
	}
	page, ok := v.Manifest.Page(pageID)
	if !ok {
		return OpenedPage{}, plugin.ErrNotFound
	}
	token, exp, err := s.o.Pages.Mint(ctx, PageGrant{App: c.App, User: c.User, Org: c.Org, OrgRoles: c.OrgRoles,
		InstallID: in.ID(), PluginID: in.PluginID, PageID: page.ID})
	if err != nil {
		return OpenedPage{}, err
	}
	u := page.URL
	if page.File != "" {
		u = strings.TrimSuffix(s.o.PagesURL, "/") + PagePath(in.PluginID, in.Version, page.File)
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: "user", ActorID: c.User, Action: "page.open", Resource: "install",
		ResourceID: in.ID(), Outcome: "success", Attrs: map[string]any{"page": page.ID}})
	return OpenedPage{URL: u, Token: token, BridgeURL: s.o.BridgeURL, Expires: exp,
		Permissions: v.Manifest.Permissions, Options: in.Options}, nil
}

// PagePath is where the pages origin serves a file of a version.
func PagePath(pluginID, version, file string) string {
	parts := strings.Split(file, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "/v/" + pluginID + "/" + url.PathEscape(version) + "/" + strings.Join(parts, "/")
}

func cmpErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// Bridge is a page's grant, as the bridge's caller.
type Bridge struct {
	PageGrant
}

func (b Bridge) caller() Caller {
	return Caller{App: b.App, User: b.User, Org: b.Org, OrgRoles: b.OrgRoles}
}

// install returns the bridge's install, as long as its user still sees it.
func (s *Service) bridgeInstall(ctx context.Context, b Bridge) (*plugin.Install, plugin.Version, error) {
	in, err := s.readable(ctx, b.caller(), b.InstallID)
	if err != nil {
		return nil, plugin.Version{}, err
	}
	if in.PluginID != b.PluginID {
		return nil, plugin.Version{}, plugin.ErrNotFound
	}
	if !in.Enabled {
		return nil, plugin.Version{}, plugin.ErrDisabledInstall
	}
	v, err := s.o.Store.Version(ctx, in.PluginID, in.Version)
	return in, v, err
}

// BridgeCall calls a tool of the page's own plugin as the page's user. A
// tool set to ask fails with ErrNeedsApproval: the page asks the user
// itself before calling.
func (s *Service) BridgeCall(ctx context.Context, b Bridge, tool string, args json.RawMessage) (*dock.Result, error) {
	c := b.caller()
	in, v, err := s.bridgeInstall(ctx, b)
	if err != nil {
		return nil, err
	}
	if ok, err := s.allowed(ctx, c.App, in.PluginID); err != nil || !ok {
		return nil, cmpErr(err, plugin.ErrNotAllowed)
	}
	if name, t, ok := plugin.Split(tool); ok && name == in.PluginID {
		tool = t
	}
	t, ok := v.Manifest.Tool(tool)
	if !ok && v.Manifest.Runtime == plugin.Remote && len(v.Manifest.Tools) == 0 {
		tools, err := s.remoteTools(ctx, c, in, v)
		if err != nil {
			return nil, err
		}
		for _, x := range tools {
			if x.Name == tool {
				t, ok = x, true
			}
		}
	}
	if !ok {
		return nil, plugin.Invalid("tool", "the plugin has no tool "+tool)
	}
	app, _, err := s.o.Store.AppPlugin(ctx, c.App, in.PluginID)
	if err != nil {
		return nil, err
	}
	e := entry{name: tool, install: in, version: v, tool: t, app: app}
	call, err := dock.NewCall(tool, args, principal(c))
	if err != nil {
		return nil, plugin.Invalid("arguments", "must be a JSON object")
	}
	outcome, reason := "success", ""
	defer func() {
		s.audit(ctx, AuditEvent{App: c.App, ActorKind: "user", ActorID: c.User, Action: "tool.call", Resource: "install",
			ResourceID: in.ID(), Outcome: outcome, Reason: reason,
			Attrs: map[string]any{"tool": tool, "plugin": in.PluginID, "via": "page:" + b.PageID, "digest": call.Digest}})
	}()
	switch s.permission(c, e) {
	case plugin.Deny:
		outcome = "denied"
		return nil, plugin.ErrDenied
	case plugin.Ask:
		outcome, reason = "denied", "needs approval"
		return nil, plugin.ErrNeedsApproval
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	res, err := s.run(ctx, c, e, json.RawMessage(call.Arguments))
	if err != nil {
		outcome, reason = "failed", err.Error()
		return nil, err
	}
	if res.IsError {
		outcome = "failed"
	}
	return res, nil
}

// BridgeOptions returns the page's install's options.
func (s *Service) BridgeOptions(ctx context.Context, b Bridge) (map[string]any, error) {
	in, _, err := s.bridgeInstall(ctx, b)
	if err != nil {
		return nil, err
	}
	return in.Options, nil
}

// SetBridgeOptions replaces the page's install's options, when its user may
// change the install.
func (s *Service) SetBridgeOptions(ctx context.Context, b Bridge, options map[string]any) (map[string]any, error) {
	in, err := s.UpdateInstall(ctx, UpdateRequest{Caller: b.caller(), InstallID: b.InstallID, Change: plugin.Change{Options: nonNil(options)}})
	if err != nil {
		return nil, err
	}
	return in.Options, nil
}

func nonNil(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// PageFileOf returns the blob key of a file of an approved version's pages.
func (s *Service) PageFileOf(ctx context.Context, pluginID, version, name string) (string, error) {
	v, err := s.o.Store.Version(ctx, pluginID, version)
	if err != nil {
		return "", err
	}
	if !v.Installable() {
		return "", plugin.ErrNotFound
	}
	key, ok := PageFile(v.Manifest, name)
	if !ok {
		return "", plugin.ErrNotFound
	}
	return key, nil
}

// Blob reads a blob, for the pages origin.
func (s *Service) Blob(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return s.o.Blobs.Get(ctx, key)
}
