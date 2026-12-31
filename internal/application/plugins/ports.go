package plugins

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
)

// Store keeps berth's data. Its methods take the transaction ctx carries,
// if any; Tx runs fn in one, joining an outer one.
type Store interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error

	SaveSource(ctx context.Context, s *plugin.Source) error
	// LockSource holds the registry configuration stable while publishing
	// a version. Both methods reject a missing or changed configuration.
	LockSource(ctx context.Context, source plugin.Source) error
	FinishSync(ctx context.Context, source plugin.Source) error
	Source(ctx context.Context, id string) (plugin.Source, error)
	Sources(ctx context.Context) ([]plugin.Source, error)
	DeleteSource(ctx context.Context, id string) error

	SavePlugin(ctx context.Context, p plugin.Plugin) error
	Plugin(ctx context.Context, id string) (plugin.Plugin, error)
	Plugins(ctx context.Context) ([]plugin.Plugin, error)
	// AddVersion stores a new version; it fails with plugin.ErrConflict
	// when the plugin has it already.
	AddVersion(ctx context.Context, v plugin.Version) error
	Version(ctx context.Context, pluginID, version string) (plugin.Version, error)
	Versions(ctx context.Context, pluginID string) ([]plugin.Version, error)
	// InstalledVersions returns the versions that installs run. One that is
	// gone is not among them.
	InstalledVersions(ctx context.Context, installs []*plugin.Install) ([]plugin.Version, error)
	SetReview(ctx context.Context, pluginID, version string, review plugin.Review, note string) error

	AppPlugin(ctx context.Context, app, pluginID string) (plugin.AppPlugin, bool, error)
	// AppPlugins returns an app's decisions on the plugins, or on every
	// plugin it decided of without any.
	AppPlugins(ctx context.Context, app string, pluginIDs ...string) ([]plugin.AppPlugin, error)
	SaveAppPlugin(ctx context.Context, a plugin.AppPlugin) error

	// SaveInstall inserts a new install or updates one at the version it
	// was loaded at, failing with plugin.ErrConflict when it moved on.
	SaveInstall(ctx context.Context, in *plugin.Install) error
	DeleteInstall(ctx context.Context, in *plugin.Install) error
	Install(ctx context.Context, id string) (*plugin.Install, error)
	FindInstall(ctx context.Context, app string, scope plugin.Scope, owner, pluginID string) (*plugin.Install, error)
	// Installs lists the installs of the owners, in the app.
	Installs(ctx context.Context, app string, owners ...Owner) ([]*plugin.Install, error)
	// InstallsOf lists the enabled installs of a plugin in an app.
	InstallsOf(ctx context.Context, app, pluginID string) ([]*plugin.Install, error)

	SetCredential(ctx context.Context, installID, name, sealed string) error
	Credentials(ctx context.Context, installID string) (map[string]string, error)
	// LockCredential reads a sealed credential for update, in a
	// transaction, failing with plugin.ErrNotFound when it is not set.
	LockCredential(ctx context.Context, installID, name string) (string, error)
	DeleteCredential(ctx context.Context, installID, name string) error

	SaveAuthState(ctx context.Context, s AuthState) error
	// AuthState reads a sign-in that nobody has claimed.
	AuthState(ctx context.Context, state string) (AuthState, error)
	// TakeAuthState claims a sign-in once, before contacting the provider.
	TakeAuthState(ctx context.Context, state string) (AuthState, error)
	// FinishAuthState locks the original installation and consumes the claim
	// in the same transaction as the token write.
	FinishAuthState(ctx context.Context, state string, installID string, revision int64) error

	SaveApproval(ctx context.Context, a *plugin.Approval) error
	// LockApproval reads an approval for update, in a transaction.
	LockApproval(ctx context.Context, id string) (*plugin.Approval, error)
	Approval(ctx context.Context, id string) (*plugin.Approval, error)
	// FindApproval returns the newest approval for exactly this call.
	FindApproval(ctx context.Context, key ApprovalKey) (*plugin.Approval, error)
	Approvals(ctx context.Context, f ApprovalFilter) ([]*plugin.Approval, error)
	// UndecidedApprovals counts a caller's approvals that wait at now, or
	// would had the caller not withdrawn them.
	UndecidedApprovals(ctx context.Context, app, caller string, now time.Time) (int, error)
	// PruneApprovals deletes up to limit approvals that ended before before.
	PruneApprovals(ctx context.Context, before time.Time, limit int) (int, error)
	// ExpiredApprovals returns pending approvals past their time.
	ExpiredApprovals(ctx context.Context, now time.Time, limit int) ([]*plugin.Approval, error)
	// StaleApprovals returns running approvals decided before before.
	StaleApprovals(ctx context.Context, before time.Time, limit int) ([]*plugin.Approval, error)
	// LockCall holds a caller's call through an endpoint until the
	// transaction ends, so that only one approval opens for it.
	LockCall(ctx context.Context, key ApprovalKey) error
	DeleteApprovals(ctx context.Context, installID string) error
}

// Owner names whose installs to read.
type Owner struct {
	Scope plugin.Scope
	ID    string
}

// ApprovalKey scopes dock's tool and argument digest to one caller,
// endpoint and revision of an install.
type ApprovalKey struct {
	App, InstallID           string
	InstallRevision          int64
	Caller, Endpoint, Digest string
}

// ApprovalFilter selects approvals.
type ApprovalFilter struct {
	App        string
	Owners     []string
	CallerID   string
	State      plugin.ApprovalState
	BeforeTime time.Time
	BeforeID   string
	Limit      int
}

// AuthState is an OAuth sign-in in progress.
type AuthState struct {
	State     string
	InstallID string
	App       string
	User      string
	// Flow is the sign-in's own data, sealed: the PKCE verifier, the
	// client and the endpoints.
	Flow      string
	ReturnURL string
	ExpiresAt time.Time
}

// Blobs keeps package tarballs and page files.
type Blobs interface {
	Put(ctx context.Context, key string, data []byte, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, string, error)
}

// Sealer seals secrets at rest, bound to ad, such as the ID of their row.
type Sealer interface {
	Seal(plain, ad string) string
	Open(sealed, ad string) (string, error)
}

// Fetcher reads registries and packages from the network.
type Fetcher interface {
	// Get reads url, at most limit bytes.
	Get(ctx context.Context, url string, limit int64) ([]byte, error)
}

// Package is a hosted plugin's package as a runtime gets it.
type Package struct {
	PluginID  string
	Version   string
	Integrity string
	// RequireEvents asks inspection to verify a declared event hook.
	RequireEvents bool
	// Tarball is the npm tarball.
	Tarball []byte
}

// Target is what a runtime needs for one install's call.
type Target struct {
	Install  *plugin.Install
	Version  *plugin.Version
	Manifest *plugin.Manifest
	// Credentials are the install's secrets, opened, by name.
	Credentials map[string]string
	// Token is a remote plugin's OAuth access token.
	Token string
	// Agent is the machine that calls, or empty for the owner.
	Agent string
	// Package loads a hosted plugin's package when the runtime needs it.
	Package func(ctx context.Context) (Package, error)
	// Stamp changes whenever what a cell loaded with changes: the version,
	// the options and the credentials.
	Stamp string
}

// Runtime runs plugins' tools.
type Runtime interface {
	// Tools lists the tools of a remote plugin that declares none, from
	// its server.
	Tools(ctx context.Context, t Target) ([]plugin.Tool, error)
	// Call runs tool with args, which are a JSON object.
	Call(ctx context.Context, t Target, tool string, args json.RawMessage) (*dock.Result, error)
}

// Inspector loads a hosted package once, without credentials, and lists
// its tools.
type Inspector interface {
	Inspect(ctx context.Context, p Package) ([]plugin.Tool, error)
}

// OAuthTarget identifies which app and plugin requested the sign-in.
// The app and plugin come from the install, outside the remote manifest.
type OAuthTarget struct {
	App, Plugin string
	Server      *plugin.Server
}

// OAuthBinding identifies an operator registration without persisting its
// secret. The resource, client ID and token endpoint travel with the flow.
type OAuthBinding struct {
	App    string   `json:"app"`
	Plugin string   `json:"plugin"`
	Issuer string   `json:"issuer"`
	Scopes []string `json:"scopes"`
}

// OAuth runs remote plugins' OAuth 2.1 sign-ins.
type OAuth interface {
	// Begin prepares a sign-in to server and returns the URL to open and
	// the flow to keep until the callback.
	Begin(ctx context.Context, target OAuthTarget, redirectURI, state string) (url string, flow *OAuthFlow, err error)
	// Exchange trades the callback's code for tokens.
	Exchange(ctx context.Context, flow *OAuthFlow, code string) (Token, error)
	// Refresh renews tokens with their refresh token.
	Refresh(ctx context.Context, t Token) (Token, error)
}

// OAuthFlow is what a sign-in keeps until its callback.
type OAuthFlow struct {
	Binding      *OAuthBinding `json:"binding,omitempty"`
	Verifier     string        `json:"verifier"`
	TokenURL     string        `json:"token_url"`
	ClientID     string        `json:"client_id"`
	ClientSecret string        `json:"client_secret,omitempty"`
	RedirectURI  string        `json:"redirect_uri"`
	Resource     string        `json:"resource"`
}

// Token is a sign-in's tokens and what renews them.
type Token struct {
	Binding      *OAuthBinding `json:"binding,omitempty"`
	Access       string        `json:"access_token"`
	Refresh      string        `json:"refresh_token,omitempty"`
	Expiry       time.Time     `json:"expiry,omitzero"`
	TokenURL     string        `json:"token_url"`
	ClientID     string        `json:"client_id"`
	ClientSecret string        `json:"client_secret,omitempty"`
	Resource     string        `json:"resource,omitempty"`
}

// Notifier tells the app's backend what happened, in the transaction of
// ctx, such as by a webhook enqueued with the change.
type Notifier interface {
	Notify(ctx context.Context, app string, events ...Notice) error
}

// Notice is one event for an app's backend.
type Notice struct {
	ID   string
	Type string
	// Key orders the notices of one subject, such as an install.
	Key     string
	Payload json.RawMessage
}

// Hooks delivers app events to the plugins that subscribe to them.
type Hooks interface {
	Deliver(ctx context.Context, ds ...HookDelivery) error
}

// HookDelivery is one app event for one install.
type HookDelivery struct {
	InstallID string
	Hosted    bool
	Type      string
	Payload   json.RawMessage
}

// Audit records what happened, in the transaction of ctx.
type Audit interface {
	Record(ctx context.Context, e AuditEvent) error
}

// AuditEvent is one audit record.
type AuditEvent struct {
	App        string
	ActorKind  string // user, agent, service or system
	ActorID    string
	OnBehalfOf string
	Action     string
	Resource   string
	ResourceID string
	Outcome    string // success, denied, failed or pending
	Reason     string
	Attrs      map[string]any
}

// Limiter takes a token for a caller in an app. It returns
// plugin.ErrRateLimited if none is available, or an error on failure.
type Limiter interface {
	Allow(ctx context.Context, app, caller string) error
}

// IDs makes IDs.
type IDs interface{ New() string }

// PageTokens mints the short-lived tokens that admit a page to the bridge.
type PageTokens interface {
	Mint(ctx context.Context, p PageGrant) (token string, expires time.Time, err error)
}

// PageGrant is what a bridge token admits: one page of one install, for
// one user of an app.
type PageGrant struct {
	App       string
	User      string
	Org       string
	OrgRoles  []string
	InstallID string
	PluginID  string
	PageID    string
	Version   string
}
