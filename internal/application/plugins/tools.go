package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
)

// CallTimeout bounds one tool call, a little above the Bun host's own
// 55 seconds, which it shares with magpie.
const CallTimeout = 60 * time.Second

// served is an install whose plugin may run.
type served struct {
	install *plugin.Install
	version plugin.Version
	// app is the app's decision on the plugin.
	app plugin.AppPlugin
}

// entry is a tool that one of the caller's installs serves.
type entry struct {
	served
	// name is what the endpoint calls it.
	name string
	tool plugin.Tool
}

// served returns the installs whose plugins the app offers and whose
// versions are approved, in their order.
func (s *Service) served(ctx context.Context, app string, installs []*plugin.Install) ([]served, error) {
	if len(installs) == 0 {
		return nil, nil
	}
	policy, err := s.policy(app)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(installs))
	for i, in := range installs {
		ids[i] = in.PluginID
	}
	decisions, versions, err := s.installed(ctx, app, installs, ids)
	if err != nil {
		return nil, err
	}
	out := make([]served, 0, len(installs))
	for _, in := range installs {
		a, decided := decisions[in.PluginID]
		v, ok := versions[versionKey{in.PluginID, in.Version}]
		if !policy.allows(app, v.OwnerApp, a, decided) {
			continue
		}
		if !ok {
			return nil, errs.Wrap(plugin.ErrNotFound, "version "+in.PluginID+"@"+in.Version)
		}
		if v.Installable() {
			out = append(out, served{install: in, version: v, app: a})
		}
	}
	return out, nil
}

type versionKey struct{ plugin, version string }

// installed reads the app's decisions on the plugins ids, which installs are
// of, and the versions that installs run.
func (s *Service) installed(ctx context.Context, app string, installs []*plugin.Install, ids []string) (map[string]plugin.AppPlugin, map[versionKey]plugin.Version, error) {
	decided, err := s.o.Store.AppPlugins(ctx, app, ids...)
	if err != nil {
		return nil, nil, err
	}
	decisions := make(map[string]plugin.AppPlugin, len(decided))
	for _, a := range decided {
		decisions[a.PluginID] = a
	}
	list, err := s.o.Store.InstalledVersions(ctx, installs)
	if err != nil {
		return nil, nil, err
	}
	versions := make(map[versionKey]plugin.Version, len(list))
	for _, v := range list {
		versions[versionKey{v.PluginID, v.Version}] = v
	}
	return decisions, versions, nil
}

// permitted checks an app and a reviewed version before a single-install
// operation. Setup (including OAuth) may run while an install is disabled.
func (s *Service) permitted(ctx context.Context, in *plugin.Install, version string) (served, error) {
	policy, err := s.policy(in.App)
	if err != nil {
		return served{}, err
	}
	a, ok, err := s.o.Store.AppPlugin(ctx, in.App, in.PluginID)
	if err != nil {
		return served{}, err
	}
	v, err := s.o.Store.Version(ctx, in.PluginID, version)
	if !policy.allows(in.App, v.OwnerApp, a, ok) {
		return served{}, plugin.ErrNotAllowed
	}
	if err != nil {
		return served{}, err
	}
	if !v.Installable() {
		return served{}, plugin.ErrNotApproved
	}
	return served{install: in, version: v, app: a}, nil
}

func (s *Service) active(ctx context.Context, in *plugin.Install) (served, error) {
	if !in.Enabled {
		return served{}, plugin.ErrDisabledInstall
	}
	return s.permitted(ctx, in, in.Version)
}

// entries lists the tools that serve the caller, through the endpoint of
// pluginID, or the aggregated endpoint when it is empty. A user's own
// install wins over their organization's.
func (s *Service) entries(ctx context.Context, c Caller, pluginID string) ([]entry, error) {
	owners := s.owners(c)
	if len(owners) == 0 {
		return nil, nil
	}
	installs, err := s.o.Store.Installs(ctx, c.App, owners...)
	if err != nil {
		return nil, err
	}
	chosen := map[string]*plugin.Install{}
	for _, in := range installs {
		if pluginID != "" && in.PluginID != pluginID {
			continue
		}
		if prev, ok := chosen[in.PluginID]; ok && prev.Scope == plugin.UserScope {
			continue
		}
		chosen[in.PluginID] = in
	}
	serving := make([]*plugin.Install, 0, len(chosen))
	for _, id := range slices.Sorted(maps.Keys(chosen)) {
		if in := chosen[id]; in.Serves(c.Agent) {
			serving = append(serving, in)
		}
	}
	servedInstalls, err := s.served(ctx, c.App, serving)
	if err != nil {
		return nil, err
	}
	var out []entry
	for _, sv := range servedInstalls {
		in, v := sv.install, sv.version
		if v.Manifest.Runtime == plugin.ContentOnly {
			continue // agents read it; it has no tools
		}
		id := in.PluginID
		tools, err := s.installTools(ctx, c, in, v)
		if err != nil {
			s.o.Logger.WarnContext(ctx, "remote plugin's tools not listed", slog.String("plugin", id), slog.String("install", in.ID()), slog.Any("error", err))
			continue
		}
		for _, t := range tools {
			name := t.Name
			if pluginID == "" {
				name = plugin.Qualified(id, t.Name)
			}
			out = append(out, entry{served: sv, name: name, tool: t})
		}
	}
	return out, nil
}

// installTools keeps the owner view and MCP discovery in sync. Remote
// manifests pin the reviewed names, not the server's input schemas.
func (s *Service) installTools(ctx context.Context, c Caller, in *plugin.Install, v plugin.Version) ([]plugin.Tool, error) {
	if v.Manifest.Runtime != plugin.Remote {
		return v.Manifest.Tools, nil
	}
	listed, err := s.remoteTools(ctx, c, in, v)
	if err != nil && len(v.Manifest.Tools) > 0 {
		s.o.Logger.WarnContext(ctx, "remote plugin's tools not listed; showing the declared ones", slog.String("plugin", in.PluginID), slog.String("install", in.ID()), slog.Any("error", err))
		return v.Manifest.Tools, nil
	}
	return listed, err
}

// remoteTools lists the tools of a remote plugin from its server, cached
// for each install.
func (s *Service) remoteTools(ctx context.Context, c Caller, in *plugin.Install, v plugin.Version) ([]plugin.Tool, error) {
	key := in.PluginID + "/" + in.ID() + "/" + in.Version
	return s.tools.get(key, func() ([]plugin.Tool, error) {
		t, err := s.target(ctx, c, in, v)
		if err != nil {
			return nil, err
		}
		tools, err := s.o.Runtime.Tools(ctx, t)
		if err != nil {
			return nil, err
		}
		// Tools the manifest declares pin the set that was reviewed: the
		// server cannot add one. Their schemas are the server's.
		if declared := v.Manifest.Tools; len(declared) > 0 {
			tools = slices.DeleteFunc(tools, func(t plugin.Tool) bool {
				return !slices.ContainsFunc(declared, func(d plugin.Tool) bool { return d.Name == t.Name })
			})
		}
		m := *v.Manifest
		if err := m.SetTools(tools); err != nil {
			return nil, err
		}
		return m.Tools, nil
	})
}

// target is what the runtime needs to run one install's tools.
func (s *Service) target(ctx context.Context, c Caller, in *plugin.Install, v plugin.Version) (Target, error) {
	creds, sealed, err := s.credentials(ctx, in.ID())
	if err != nil {
		return Target{}, err
	}
	m := v.Manifest
	for _, cr := range m.Credentials {
		if _, ok := creds[cr.Name]; cr.Required && !ok {
			return Target{}, errs.Wrap(plugin.ErrCredentials, "credential "+cr.Name+" is not set",
				errs.Public.Attr(fmt.Sprintf("The plugin %s needs the credential %q. Set it in the app first.", m.Name, cmpOr(cr.Label, cr.Name))))
		}
	}
	t := Target{Install: in, Version: &v, Manifest: m, Credentials: creds, Agent: c.Agent}
	if m.NeedsSignIn() {
		if t.Token, err = s.token(ctx, in.ID(), sealed, OAuthTarget{App: c.App, Plugin: in.PluginID, Server: m.Server}); err != nil {
			return Target{}, err
		}
		if t.Token == "" {
			return Target{}, errs.Wrap(plugin.ErrCredentials, "not signed in",
				errs.Public.Attr(fmt.Sprintf("The plugin %s needs a sign-in. Sign in from the app first.", m.Name)))
		}
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%d\x00", v.Version, v.Integrity, in.Root.Version())
	for _, name := range slices.Sorted(maps.Keys(sealed)) {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00", name, sealed[name])
	}
	t.Stamp = hex.EncodeToString(h.Sum(nil))[:16]
	if m.Runtime == plugin.Hosted {
		t.Package = func(ctx context.Context) (Package, error) { return s.Package(ctx, v) }
	}
	return t, nil
}

// permission decides an entry's calls.
func (s *Service) permission(c Caller, e entry) plugin.Permission {
	policy, _ := s.policy(c.App)
	version := e.tool.Permission
	if version == plugin.Unset {
		version = e.version.Manifest.DefaultPermission
	}
	return plugin.Rules{
		App:     e.app.Permissions[e.tool.Name],
		Install: e.install.Permissions[e.tool.Name],
		Version: version,
		Default: policy.DefaultPermission,
	}.Decide()
}

// admit charges a tool call to its caller's rate. Each call is charged
// once, when it is made, whether it runs, waits for approval or is refused.
func (s *Service) admit(ctx context.Context, c Caller) error {
	if s.o.Limits == nil {
		return nil
	}
	return s.o.Limits.Allow(ctx, c.App, c.Actor())
}

// run calls an entry's tool, for a call that was admitted.
func (s *Service) run(ctx context.Context, c Caller, e entry, args json.RawMessage) (*dock.Result, error) {
	t, err := s.target(ctx, c, e.install, e.version)
	if err != nil {
		return nil, err
	}
	res, err := s.o.Runtime.Call(ctx, t, e.tool.Name, args)
	if err != nil {
		return nil, err
	}
	if res == nil {
		res = &dock.Result{}
	}
	return res, nil
}

// principal is how dock carries a caller.
func principal(c Caller) dock.Principal {
	p := dock.Principal{Subject: c.Actor(), Tenant: c.App, Kind: actorKind(c), Attrs: map[string]string{}}
	if c.User != "" {
		p.Attrs["user"] = c.User
	}
	if c.Agent != "" {
		p.Attrs["agent"] = c.Agent
	}
	if c.Org != "" {
		p.Attrs["org"] = c.Org
	}
	if len(c.OrgRoles) > 0 {
		p.Attrs["org_roles"] = strings.Join(c.OrgRoles, ",")
	}
	return p
}

// callerOf reads a caller back from its principal.
func callerOf(p dock.Principal) Caller {
	c := Caller{App: p.Tenant, User: p.Attrs["user"], Agent: p.Attrs["agent"], Org: p.Attrs["org"]}
	if r := p.Attrs["org_roles"]; r != "" {
		c.OrgRoles = strings.Split(r, ",")
	}
	return c
}

// Server returns the MCP server of the caller's tools: all of them, named
// plugin__tool, or one plugin's under their own names when pluginID is
// set. It is built for one request.
func (s *Service) Server(ctx context.Context, c Caller, pluginID string) (*dock.Server, error) {
	entries, err := s.entries(ctx, c, pluginID)
	if err != nil {
		return nil, err
	}
	return s.serverFor(ctx, c, pluginID, entries)
}

func (s *Service) serverFor(ctx context.Context, c Caller, pluginID string, entries []entry) (*dock.Server, error) {
	byName := make(map[string]entry, len(entries))
	for _, e := range entries {
		byName[e.name] = e
	}
	name := "berth"
	if pluginID != "" {
		name = "berth-" + pluginID
	}
	srv, err := dock.NewServer(dock.Options{
		Name:         name,
		Version:      s.o.Version,
		Instructions: s.instructions(entries, pluginID),
		Identity:     dock.Static(principal(c)),
		Authorize: func(ctx context.Context, t dock.Tool, call dock.Call) (dock.Decision, error) {
			if err := s.admit(ctx, c); err != nil {
				msg, ok := errs.Public.Outer(err)
				if !ok {
					return dock.Decision{}, err
				}
				return dock.Decision{Effect: dock.Deny, Reason: msg}, nil
			}
			e, ok := byName[t.Name()]
			if !ok {
				return dock.Decision{Effect: dock.Deny}, nil
			}
			switch s.permission(c, e) {
			case plugin.Allow:
				return dock.Decision{Effect: dock.Allow}, nil
			case plugin.Deny:
				return dock.Decision{Effect: dock.Deny, Reason: "The owner does not allow this tool."}, nil
			}
			return dock.Decision{Effect: dock.NeedsApproval, Reason: fmt.Sprintf("%s wants to run %s of the plugin %s.", cmpOr(c.Agent, "An agent"), e.tool.Name, e.version.Manifest.Name)}, nil
		},
		Approvals:    approvals{s: s, endpoint: pluginID, byName: byName},
		Timeout:      CallTimeout,
		AllowedHosts: s.o.MCPHosts,
		Observer: func(ctx context.Context, ev dock.Event) {
			e, ok := byName[ev.Tool]
			if s.overLimit(ctx, c, ev) {
				return
			}
			tool := ev.Tool
			if !ok && len(tool) > maxToolName {
				tool = tool[:maxToolName]
			}
			attrs := map[string]any{"tool": strings.ToValidUTF8(tool, ""), "outcome": string(ev.Outcome), "duration_ms": ev.Duration.Milliseconds(), "digest": ev.Digest}
			if ev.Ticket != "" {
				attrs["approval"] = ev.Ticket
			}
			id := ""
			if ok {
				id = e.install.ID()
				attrs["plugin"] = e.install.PluginID
				attrs["version"] = e.version.Version
			}
			if ev.Err != nil {
				attrs["error"] = ev.Err.Error()
			}
			s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Actor(), OnBehalfOf: c.User,
				Action: "tool.call", Resource: "install", ResourceID: id, Outcome: auditOutcome(ev.Outcome), Reason: ev.Reason, Attrs: attrs})
		},
		Logger: s.o.Logger,
	})
	if err != nil {
		return nil, err
	}
	tools := make([]dock.Tool, len(entries))
	for i, e := range entries {
		tools[i] = s.dockTool(c, e)
	}
	s.addTools(ctx, srv, tools)
	return srv, nil
}

// maxToolName is the longest name dock gives a tool. A caller may ask for a
// longer one, which the audit trail need not keep whole.
const maxToolName = 128

// overLimit reports whether a call went past its caller's rate. Such a call
// did nothing and leaves no audit record, which would let the caller fill
// the trail at any rate. dock refuses calls of unknown tools and with
// invalid arguments before it authorizes them, so those are charged here.
func (s *Service) overLimit(ctx context.Context, c Caller, ev dock.Event) bool {
	switch {
	case ev.Approved:
		return false
	case ev.Outcome == dock.OutcomeUnknownTool, ev.Outcome == dock.OutcomeInvalid:
		return errors.Is(s.admit(ctx, c), plugin.ErrRateLimited)
	}
	msg, _ := errs.Public.Outer(plugin.ErrRateLimited)
	return ev.Outcome == dock.OutcomeDenied && ev.Reason == msg
}

// addTools adds tools at once, since each Add copies the server's table.
// dock then takes all or none, so it halves a set that is refused until the
// tools at fault are alone, and leaves those out.
func (s *Service) addTools(ctx context.Context, srv *dock.Server, tools []dock.Tool) {
	err := srv.Add(tools...)
	switch {
	case err == nil:
	case len(tools) == 1:
		s.o.Logger.WarnContext(ctx, "tool not served", slog.String("tool", tools[0].Name()), slog.Any("error", err))
	default:
		s.addTools(ctx, srv, tools[:len(tools)/2])
		s.addTools(ctx, srv, tools[len(tools)/2:])
	}
}

func (s *Service) instructions(entries []entry, pluginID string) string {
	if len(entries) == 0 {
		return "No plugins are installed for you yet."
	}
	if pluginID != "" {
		return entries[0].version.Manifest.Summary
	}
	seen := map[string]bool{}
	var b strings.Builder
	b.WriteString("Tools of the plugins installed for you, named plugin__tool.")
	for _, e := range entries {
		m := e.version.Manifest
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		fmt.Fprintf(&b, "\n- %s (%s__*)", m.Name, m.ID)
		if m.Summary != "" {
			b.WriteString(": " + m.Summary)
		}
	}
	return b.String()
}

func auditOutcome(o dock.Outcome) string {
	switch o {
	case dock.OutcomeOK, dock.OutcomeReplayed:
		return "success"
	case dock.OutcomeDenied:
		return "denied"
	case dock.OutcomePending:
		return "pending"
	}
	return "failed"
}

// dockTool is an entry as dock serves it.
func (s *Service) dockTool(c Caller, e entry) dock.Tool {
	schema, err := dock.ParseSchema(e.tool.Input)
	if err != nil || schema["type"] != "object" {
		schema = dock.Object()
	}
	spec := dock.Spec{Description: e.tool.Description, Input: schema, AllowUnknown: true, Timeout: CallTimeout}
	if e.tool.ReadOnly {
		spec.Annotations.ReadOnly = dock.Yes
	}
	return dock.NewTool(e.name, spec, func(ctx context.Context, args jsontext.Value) (*dock.Result, error) {
		res, err := s.run(ctx, c, e, args)
		if err != nil {
			return nil, toolError(err)
		}
		return res, nil
	})
}

// toolError is what the model reads of a failure: the public message of
// berth's errors, or dock's internal error otherwise.
func toolError(err error) error {
	if msg, ok := errs.Public.Outer(err); ok {
		return dock.Fail(msg)
	}
	return err
}

// toolCache keeps remote servers' tool lists.
type toolCache struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]cachedTools
}

type cachedTools struct {
	tools []plugin.Tool
	at    time.Time
}

func newToolCache(ttl time.Duration) *toolCache {
	return &toolCache{ttl: ttl, m: map[string]cachedTools{}}
}

func (c *toolCache) get(key string, load func() ([]plugin.Tool, error)) ([]plugin.Tool, error) {
	c.mu.Lock()
	v, ok := c.m[key]
	c.mu.Unlock()
	if ok && time.Since(v.at) < c.ttl {
		return v.tools, nil
	}
	tools, err := load()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if len(c.m) > 10000 {
		clear(c.m)
	}
	c.m[key] = cachedTools{tools: tools, at: time.Now()}
	c.mu.Unlock()
	return tools, nil
}

// forget drops a plugin's lists.
func (c *toolCache) forget(pluginID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if strings.HasPrefix(k, pluginID+"/") {
			delete(c.m, k)
		}
	}
}

// forgetInstall drops an install's lists.
func (c *toolCache) forgetInstall(installID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if strings.Contains(k, "/"+installID+"/") {
			delete(c.m, k)
		}
	}
}
