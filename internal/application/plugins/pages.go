package plugins

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
)

// OpenPageRequest mints a bridge grant and returns the page URL for an install.
type OpenPageRequest struct {
	Caller    Caller
	InstallID string
	PageID    string
}

// Validate checks the request.
func (r OpenPageRequest) Validate() error {
	return veto.All(
		veto.Field("install_id", r.InstallID, veto.Required),
		veto.Field("page_id", r.PageID, veto.Required),
	)
}

// BridgeCallRequest executes a tool from a plugin page over the bridge.
type BridgeCallRequest struct {
	Bridge    Bridge
	Tool      string
	Arguments json.RawMessage
}

// Validate checks the request.
func (r BridgeCallRequest) Validate() error {
	return veto.Field("tool", r.Tool, veto.Required)
}

// SetBridgeOptionsRequest replaces an install's options from a plugin page.
type SetBridgeOptionsRequest struct {
	Bridge  Bridge
	Options map[string]any
}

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
	return s.commands().openPage.Handle(ctx, OpenPageRequest{
		Caller: c, InstallID: installID, PageID: pageID,
	})
}

func (s *Service) handleOpenPage(ctx context.Context, r OpenPageRequest) (OpenedPage, error) {
	c := r.Caller
	if c.Agent != "" || c.User == "" {
		return OpenedPage{}, errs.Wrap(plugin.ErrForbidden, "agents open no pages")
	}
	if s.o.Pages == nil {
		return OpenedPage{}, errs.Wrap(plugin.ErrUnsupported, "pages are not configured")
	}
	in, err := s.readable(ctx, c, r.InstallID)
	if err != nil {
		return OpenedPage{}, err
	}
	sv, err := s.active(ctx, in)
	if err != nil {
		return OpenedPage{}, err
	}
	v := sv.version
	page, ok := v.Manifest.Page(r.PageID)
	if !ok {
		return OpenedPage{}, plugin.ErrNotFound
	}
	token, exp, err := s.o.Pages.Mint(ctx, PageGrant{App: c.App, User: c.User, Org: c.Org, OrgRoles: c.OrgRoles,
		InstallID: in.ID(), PluginID: in.PluginID, PageID: page.ID, Version: in.Version})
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

// Bridge is a page's grant, as the bridge's caller.
type Bridge struct {
	PageGrant
}

func (b Bridge) caller() Caller {
	return Caller{App: b.App, User: b.User, Org: b.Org, OrgRoles: b.OrgRoles}
}

// bridgeInstall verifies a page's original grant against the live install.
func (s *Service) bridgeInstall(ctx context.Context, b Bridge) (served, error) {
	in, err := s.readable(ctx, b.caller(), b.InstallID)
	if err != nil {
		return served{}, err
	}
	if in.PluginID != b.PluginID || in.Version != b.Version {
		return served{}, plugin.ErrNotFound
	}
	sv, err := s.active(ctx, in)
	if err != nil {
		return served{}, err
	}
	if _, ok := sv.version.Manifest.Page(b.PageID); !ok {
		return served{}, plugin.ErrNotFound
	}
	return sv, nil
}

// BridgeCall calls a tool of the page's own plugin as the page's user. A
// tool set to ask fails with ErrNeedsApproval: the page asks the user
// itself before calling.
func (s *Service) BridgeCall(ctx context.Context, b Bridge, tool string, args json.RawMessage) (*dock.Result, error) {
	return s.commands().bridgeCall.Handle(ctx, BridgeCallRequest{
		Bridge: b, Tool: tool, Arguments: args,
	})
}

func (s *Service) handleBridgeCall(ctx context.Context, r BridgeCallRequest) (*dock.Result, error) {
	b, tool, args := r.Bridge, r.Tool, r.Arguments
	c := b.caller()
	sv, err := s.bridgeInstall(ctx, b)
	if err != nil {
		return nil, err
	}
	if err := s.admit(ctx, c); err != nil {
		return nil, err
	}
	in, v := sv.install, sv.version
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
	e := entry{name: tool, served: sv, tool: t}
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
	res, err := s.run(ctx, c, e, call.Arguments)
	if err != nil {
		outcome, reason = "failed", err.Error()
		return nil, err
	}
	if res.IsError {
		outcome = "failed"
	}
	return res, nil
}

// SetBridgeOptions replaces the page's install's options, when its user may
// change the install.
func (s *Service) SetBridgeOptions(ctx context.Context, b Bridge, options map[string]any) (map[string]any, error) {
	return s.commands().setBridgeOptions.Handle(ctx, SetBridgeOptionsRequest{
		Bridge: b, Options: options,
	})
}

func (s *Service) handleSetBridgeOptions(ctx context.Context, r SetBridgeOptionsRequest) (map[string]any, error) {
	b := r.Bridge
	sv, err := s.bridgeInstall(ctx, b)
	if err != nil {
		return nil, err
	}
	in, err := s.UpdateInstall(ctx, UpdateRequest{Caller: b.caller(), Revision: sv.install.Root.Version(), InstallID: b.InstallID, Change: plugin.Change{Options: nonNil(r.Options)}})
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
