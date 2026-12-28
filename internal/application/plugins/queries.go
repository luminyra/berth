package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sort"

	"github.com/luminyra/berth/internal/domain/plugin"
)

// Pure read queries of Service. None of these mutate state or wrap in
// writ.Query; paginated approval queries live alongside them in
// approval_list.go.

// InstallInfo is an install with what its owner sees of it.
type InstallInfo struct {
	Install *plugin.Install
	Version plugin.Version
	// Credentials names the credentials that are set.
	Credentials []string
	// SignedIn reports an OAuth sign-in.
	SignedIn bool
}

// ToolInfo is a tool as an install's owner sees it.
type ToolInfo struct {
	Name       string
	Tool       plugin.Tool
	Permission plugin.Permission
}

// Receipt contains only the outcome of the machine's own aggregate MCP
// call. The caller cannot list requests, see other arguments or decide.
type Receipt struct {
	Tool   string               `json:"tool"`
	State  plugin.ApprovalState `json:"state"`
	Result json.RawMessage      `json:"result,omitempty"`
}

// Hook is where an install's plugin takes app events.
type Hook struct {
	URL    string
	Secret string // opened
	Events []string
}

// Sources lists the registries.
func (s *Service) Sources(ctx context.Context) ([]plugin.Source, error) {
	return s.o.Store.Sources(ctx)
}

// Versions lists a plugin's versions.
func (s *Service) Versions(ctx context.Context, id string) ([]plugin.Version, error) {
	return s.o.Store.Versions(ctx, id)
}

// Catalog lists every plugin.
func (s *Service) Catalog(ctx context.Context) ([]plugin.Plugin, error) {
	return s.o.Store.Plugins(ctx)
}

// AppPlugins lists an app's decisions.
func (s *Service) AppPlugins(ctx context.Context, app string) ([]plugin.AppPlugin, error) {
	return s.o.Store.AppPlugins(ctx, app)
}

// allowed reports whether an app's users may install and use a plugin.
func (s *Service) allowed(ctx context.Context, app, id string) (bool, error) {
	policy, err := s.policy(app)
	if err != nil {
		return false, err
	}
	a, ok, err := s.o.Store.AppPlugin(ctx, app, id)
	if err != nil {
		return false, err
	}
	return policy.allows(a, ok), nil
}

// offered returns the version of a plugin that the app's users install:
// the app's pinned one or the newest approved.
func (s *Service) offered(ctx context.Context, app, id string) (plugin.Plugin, plugin.Version, error) {
	ok, err := s.allowed(ctx, app, id)
	if err != nil {
		return plugin.Plugin{}, plugin.Version{}, err
	}
	if !ok {
		return plugin.Plugin{}, plugin.Version{}, plugin.ErrNotAllowed
	}
	p, err := s.o.Store.Plugin(ctx, id)
	if err != nil {
		return p, plugin.Version{}, err
	}
	version := p.Latest
	if a, ok, err := s.o.Store.AppPlugin(ctx, app, id); err != nil {
		return p, plugin.Version{}, err
	} else if ok && a.Pinned != "" {
		version = a.Pinned
	}
	if version == "" {
		return p, plugin.Version{}, plugin.ErrNotApproved
	}
	v, err := s.o.Store.Version(ctx, id, version)
	if err != nil {
		return p, v, err
	}
	if !v.Installable() {
		return p, v, plugin.ErrNotApproved
	}
	return p, v, nil
}

// ListPlugins lists the plugins the caller's app offers.
func (s *Service) ListPlugins(ctx context.Context, c Caller) ([]plugin.Plugin, error) {
	all, err := s.o.Store.Plugins(ctx)
	if err != nil {
		return nil, err
	}
	var out []plugin.Plugin
	for _, p := range all {
		if _, v, err := s.offered(ctx, c.App, p.ID); err == nil {
			p.Latest = v.Version
			out = append(out, p)
		}
	}
	return out, nil
}

// GetPlugin returns a plugin the app offers and the version installs get.
func (s *Service) GetPlugin(ctx context.Context, c Caller, id string) (plugin.Plugin, plugin.Version, error) {
	p, v, err := s.offered(ctx, c.App, id)
	if errors.Is(err, plugin.ErrNotAllowed) || errors.Is(err, plugin.ErrNotApproved) {
		err = plugin.ErrNotFound
	}
	return p, v, err
}

// readable returns an install the caller may see: their own, or their
// organization's.
func (s *Service) readable(ctx context.Context, c Caller, id string) (*plugin.Install, error) {
	in, err := s.o.Store.Install(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.App != c.App {
		return nil, plugin.ErrNotFound
	}
	switch {
	case in.Scope == plugin.UserScope && in.Owner == c.User && c.User != "":
	case in.Scope == plugin.OrgScope && in.Owner == c.Org && c.Org != "":
	default:
		return nil, plugin.ErrNotFound
	}
	return in, nil
}

// owners are whose installs serve the caller: their own, then their
// organization's.
func (s *Service) owners(c Caller) []Owner {
	var owners []Owner
	if c.User != "" {
		owners = append(owners, Owner{Scope: plugin.UserScope, ID: c.User})
	}
	if c.Org != "" {
		owners = append(owners, Owner{Scope: plugin.OrgScope, ID: c.Org})
	}
	return owners
}

// ListInstalls lists the caller's installs and their organization's.
func (s *Service) ListInstalls(ctx context.Context, c Caller) ([]InstallInfo, error) {
	owners := s.owners(c)
	if len(owners) == 0 {
		return nil, nil
	}
	installs, err := s.o.Store.Installs(ctx, c.App, owners...)
	if err != nil {
		return nil, err
	}
	out := make([]InstallInfo, 0, len(installs))
	for _, in := range installs {
		info, err := s.info(ctx, in)
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

// GetInstall returns one of the caller's installs.
func (s *Service) GetInstall(ctx context.Context, c Caller, id string) (InstallInfo, error) {
	in, err := s.readable(ctx, c, id)
	if err != nil {
		return InstallInfo{}, err
	}
	return s.info(ctx, in)
}

func (s *Service) info(ctx context.Context, in *plugin.Install) (InstallInfo, error) {
	v, err := s.o.Store.Version(ctx, in.PluginID, in.Version)
	if err != nil {
		return InstallInfo{}, err
	}
	creds, err := s.o.Store.Credentials(ctx, in.ID())
	if err != nil {
		return InstallInfo{}, err
	}
	info := InstallInfo{Install: in, Version: v}
	for name := range creds {
		if name == plugin.OAuthName {
			if v.Manifest.NeedsSignIn() {
				t, err := s.openToken(in.ID(), creds[name])
				info.SignedIn = err == nil && t.Access != "" && t.matches(OAuthTarget{App: in.App, Plugin: in.PluginID, Server: v.Manifest.Server}) && (s.fresh(t) || t.Refresh != "")
			}
			continue
		}
		info.Credentials = append(info.Credentials, name)
	}
	slices.Sort(info.Credentials)
	return info, nil
}

// InstallTools lists the tools an install serves and their effective
// permissions.
func (s *Service) InstallTools(ctx context.Context, c Caller, installID string) ([]ToolInfo, error) {
	in, err := s.readable(ctx, c, installID)
	if err != nil {
		return nil, err
	}
	sv, err := s.active(ctx, in)
	if err != nil {
		return nil, err
	}
	tools, err := s.installTools(ctx, c, in, sv.version)
	if err != nil {
		return nil, err
	}
	out := make([]ToolInfo, 0, len(tools))
	for _, t := range tools {
		e := entry{served: sv, tool: t}
		out = append(out, ToolInfo{Name: plugin.Qualified(in.PluginID, t.Name), Tool: t, Permission: s.permission(c, e)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Receipt returns the outcome of a machine's own aggregate MCP approval.
func (s *Service) Receipt(ctx context.Context, c Caller, id string) (Receipt, error) {
	if c.Agent == "" || id == "" {
		return Receipt{}, plugin.ErrNotFound
	}
	a, err := s.o.Store.Approval(ctx, id)
	if err != nil {
		return Receipt{}, err
	}
	if !s.ownsTicket(c, a) {
		return Receipt{}, plugin.ErrNotFound
	}
	reply := receiptOf(a)
	if a.State == plugin.ApprovalPending && !s.now().Before(a.ExpiresAt) {
		reply.State = plugin.ApprovalExpired
	}
	if a.State != plugin.ApprovalDone && a.State != plugin.ApprovalFailed {
		return reply, nil
	}
	// Check access again before releasing a stored result after revocation.
	if _, err := s.approvalEntry(ctx, c, a); err != nil {
		return Receipt{}, err
	}
	reply.Result = a.Result
	return reply, nil
}

func (s *Service) ownsTicket(c Caller, a *plugin.Approval) bool {
	return c.Agent != "" && a.App == c.App && a.Caller == c.Agent && a.Endpoint == "" &&
		slices.ContainsFunc(s.owners(c), func(o Owner) bool { return o.ID == a.Owner })
}

func receiptOf(a *plugin.Approval) Receipt {
	return Receipt{Tool: plugin.Qualified(a.PluginID, a.Tool), State: a.State}
}

// Package reads a hosted version's tarball.
func (s *Service) Package(ctx context.Context, v plugin.Version) (Package, error) {
	r, _, err := s.o.Blobs.Get(ctx, packagePrefix(v)+"package.tgz")
	if err != nil {
		return Package{}, err
	}
	data, err := io.ReadAll(io.LimitReader(r, s.o.MaxPackage+1))
	if err := errors.Join(err, r.Close()); err != nil {
		return Package{}, err
	}
	integrity, err := plugin.VerifiedIntegrity(data, v.Integrity)
	if err != nil {
		return Package{}, err
	}
	return Package{PluginID: v.PluginID, Version: v.Version, Integrity: integrity, Tarball: data}, nil
}

// BridgeOptions returns the page's install's options.
func (s *Service) BridgeOptions(ctx context.Context, b Bridge) (map[string]any, error) {
	sv, err := s.bridgeInstall(ctx, b)
	if err != nil {
		return nil, err
	}
	return sv.install.Options, nil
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
	key, ok := PageFile(v, name)
	if !ok {
		return "", plugin.ErrNotFound
	}
	return key, nil
}

// Blob reads a blob, for the pages origin.
func (s *Service) Blob(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return s.o.Blobs.Get(ctx, key)
}

// HookOf returns the hook of an install, at the version it runs, for the
// dispatcher of app events. It fails with ErrNotFound when the install is
// gone, disabled, or its plugin no longer takes events.
func (s *Service) HookOf(ctx context.Context, installID string) (Hook, error) {
	in, err := s.o.Store.Install(ctx, installID)
	if err != nil {
		return Hook{}, err
	}
	sv, err := s.active(ctx, in)
	if errors.Is(err, plugin.ErrDisabledInstall) || errors.Is(err, plugin.ErrNotAllowed) || errors.Is(err, plugin.ErrNotApproved) {
		return Hook{}, plugin.ErrNotFound
	}
	if err != nil {
		return Hook{}, err
	}
	v := sv.version
	if v.Manifest.Runtime != plugin.Remote || v.Manifest.Hooks == nil || v.HookSecret == "" {
		return Hook{}, plugin.ErrNotFound
	}
	secret, err := s.o.Sealer.Open(v.HookSecret, "hook:"+v.Manifest.ID+"@"+v.Manifest.Version)
	if err != nil {
		return Hook{}, err
	}
	return Hook{URL: v.Manifest.Hooks.URL, Secret: secret, Events: v.Manifest.Hooks.Events}, nil
}
