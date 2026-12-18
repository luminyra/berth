package plugin

import (
	"maps"
	"time"

	"github.com/luminyra/writ"
)

// Scope is whose an install is.
type Scope string

// Scopes.
const (
	// UserScope installs are one user's, for their own agents.
	UserScope Scope = "user"
	// OrgScope installs are an organization's, for the agents that act in
	// it. A user's own install of the same plugin wins over it.
	OrgScope Scope = "org"
)

// Install is a plugin installed for a user or an organization: the
// aggregate whose changes the owner makes. Its version is its revision.
type Install struct {
	writ.Root
	App      string
	Scope    Scope
	Owner    string
	PluginID string
	Version  string
	Enabled  bool
	Options  map[string]any
	// Permissions are the owner's, by tool name.
	Permissions map[string]Permission
	// AgentsDefault says whether agents without an entry in Agents use it.
	AgentsDefault bool
	// Agents are per-agent switches, by machine ID.
	Agents    map[string]bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Install events, which berth tells the app's backend of.
type (
	// Installed is recorded when an install is made.
	Installed struct {
		writ.EventMeta
		App      string `json:"app_id"`
		Scope    Scope  `json:"scope"`
		Owner    string `json:"owner_id"`
		PluginID string `json:"plugin_id"`
		Version  string `json:"version"`
		Actor    string `json:"actor_id"`
	}
	// InstallChanged is recorded when an install's settings change.
	InstallChanged struct {
		writ.EventMeta
		App      string `json:"app_id"`
		Owner    string `json:"owner_id"`
		PluginID string `json:"plugin_id"`
		Version  string `json:"version"`
		Enabled  bool   `json:"enabled"`
		Actor    string `json:"actor_id"`
	}
	// Uninstalled is recorded when an install is removed.
	Uninstalled struct {
		writ.EventMeta
		App      string `json:"app_id"`
		Owner    string `json:"owner_id"`
		PluginID string `json:"plugin_id"`
		Actor    string `json:"actor_id"`
	}
)

// NewInstall installs version of plugin for owner.
func NewInstall(id, app string, scope Scope, owner, pluginID, version string, options map[string]any, enabled bool, actor string, now time.Time) *Install {
	in := &Install{
		Root: writ.NewRoot(id), App: app, Scope: scope, Owner: owner, PluginID: pluginID, Version: version,
		Enabled: enabled, Options: options, Permissions: map[string]Permission{}, AgentsDefault: true,
		Agents: map[string]bool{}, CreatedAt: now, UpdatedAt: now,
	}
	if in.Options == nil {
		in.Options = map[string]any{}
	}
	in.Record(&Installed{EventMeta: writ.EventMeta{Name: "install.created", At: now}, App: app, Scope: scope, Owner: owner, PluginID: pluginID, Version: version, Actor: actor})
	return in
}

// Change is a change of an install's settings. Nil fields stay.
type Change struct {
	Enabled       *bool
	Version       *string
	Options       map[string]any
	Permissions   map[string]Permission
	AgentsDefault *bool
	Agents        map[string]bool
	ClearAgents   []string
}

// Empty reports whether the change changes nothing.
func (c Change) Empty() bool {
	return c.Enabled == nil && c.Version == nil && c.Options == nil && len(c.Permissions) == 0 &&
		c.AgentsDefault == nil && len(c.Agents) == 0 && len(c.ClearAgents) == 0
}

// Apply makes the change, which the use case checked against the version,
// and records it.
func (in *Install) Apply(c Change, actor string, now time.Time) {
	if c.Enabled != nil {
		in.Enabled = *c.Enabled
	}
	if c.Version != nil {
		in.Version = *c.Version
	}
	if c.Options != nil {
		in.Options = maps.Clone(c.Options)
	}
	for tool, p := range c.Permissions {
		if p == Unset {
			delete(in.Permissions, tool)
		} else {
			in.Permissions[tool] = p
		}
	}
	if c.AgentsDefault != nil {
		in.AgentsDefault = *c.AgentsDefault
	}
	maps.Copy(in.Agents, c.Agents)
	for _, a := range c.ClearAgents {
		delete(in.Agents, a)
	}
	in.UpdatedAt = now
	in.Record(&InstallChanged{EventMeta: writ.EventMeta{Name: "install.changed", At: now}, App: in.App, Owner: in.Owner, PluginID: in.PluginID, Version: in.Version, Enabled: in.Enabled, Actor: actor})
}

// Remove records that the install is removed.
func (in *Install) Remove(actor string, now time.Time) {
	in.Record(&Uninstalled{EventMeta: writ.EventMeta{Name: "install.removed", At: now}, App: in.App, Owner: in.Owner, PluginID: in.PluginID, Actor: actor})
}

// Serves reports whether the install gives its tools to agent, a machine
// ID, or to the owner calling as themselves when agent is empty.
func (in *Install) Serves(agent string) bool {
	if !in.Enabled {
		return false
	}
	if agent == "" {
		return true
	}
	if on, ok := in.Agents[agent]; ok {
		return on
	}
	return in.AgentsDefault
}

// Tenant is the install's isolation key: the app and the owner. A hosted
// plugin's code runs apart for each tenant.
func (in *Install) Tenant() string { return in.App + "/" + string(in.Scope) + "/" + in.Owner }
