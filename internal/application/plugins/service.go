// Package plugins is berth's application layer: the use cases of the
// market, of installs and their credentials, of the agents' tool calls and
// their approvals, and of plugin pages.
package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/conc"
	"github.com/luminyra/errs"
	"github.com/luminyra/writ"
)

// Caller is who calls a use case: a user of an app, or one of its
// machines, such as an AI agent, acting for its owner.
type Caller struct {
	App string
	// User is the person: the caller, or the owner of the calling machine.
	// Empty for a machine the app's backend owns.
	User string
	// Agent is the calling machine's ID, empty when a user calls.
	Agent string
	// Org is the organization the caller acts in, and OrgRoles the
	// caller's roles in it.
	Org      string
	OrgRoles []string
}

// Actor is the caller's ID for the audit trail.
func (c Caller) Actor() string {
	if c.Agent != "" {
		return c.Agent
	}
	return c.User
}

// OrgAdmin reports whether the caller may change its organization's
// installs.
func (c Caller) OrgAdmin(org string) bool {
	return c.Org != "" && c.Org == org && c.Agent == "" &&
		(slices.Contains(c.OrgRoles, "owner") || slices.Contains(c.OrgRoles, "admin"))
}

// AppPolicy is what an app's configuration says of plugins.
type AppPolicy struct {
	// Open lets the app's users install every approved plugin that the app
	// has not forbidden; closed, only those it allowed.
	Open bool
	// DefaultPermission applies to tools that nothing else decides.
	DefaultPermission plugin.Permission
	// ReturnURLs are the prefixes that sign-ins may return to.
	ReturnURLs []string
}

// allows reports whether the app offers a plugin: as it decided, or else as
// the policy says.
func (p AppPolicy) allows(a plugin.AppPlugin, decided bool) bool {
	if decided {
		return a.Allowed
	}
	return p.Open
}

// Options configure the service.
type Options struct {
	Store     Store
	Blobs     Blobs
	Sealer    Sealer
	Fetcher   Fetcher
	Runtime   Runtime
	Inspector Inspector
	OAuth     OAuth
	Notifier  Notifier
	Hooks     Hooks
	// HostedEvent hands an app event to the install's isolated cell.
	HostedEvent func(context.Context, Target, json.RawMessage) error
	Audit       Audit
	IDs         IDs
	Pages       PageTokens
	// PagesURL is the origin pages are served from, and BridgeURL where
	// their bridge calls berth.
	PagesURL, BridgeURL string
	// Limits bounds each caller's tool calls; nil sets no bound.
	Limits Limiter
	Apps   map[string]AppPolicy
	// CallbackURL is berth's OAuth redirect URI.
	CallbackURL string
	// ApprovalTTL is how long an approval waits; ApprovalReuse is how long
	// a decided one answers the same call again.
	ApprovalTTL, ApprovalReuse time.Duration
	// ToolsTTL is how long a remote server's tool list is cached.
	ToolsTTL time.Duration
	// MaxPackage bounds a package tarball.
	MaxPackage int64
	// Version is berth's version, which MCP clients see.
	Version string
	// MCPHosts are the Host headers the MCP endpoints accept; empty
	// accepts loopback hosts on a loopback listener and any otherwise.
	MCPHosts []string
	Logger   *slog.Logger
	Now      func() time.Time
}

// Service runs the use cases.
type Service struct {
	o Options

	install   writ.Command[InstallRequest, *plugin.Install]
	update    writ.Command[UpdateRequest, *plugin.Install]
	uninstall writ.Command[UninstallRequest, struct{}]
	tools     *toolCache
	// refreshes renews each install's OAuth tokens once at a time.
	refreshes *conc.Singleflight[string, string]
}

// New returns the service.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Blobs == nil || o.Sealer == nil || o.Runtime == nil || o.IDs == nil {
		return nil, errors.New("plugins: Store, Blobs, Sealer, Runtime and IDs are required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ApprovalTTL <= 0 {
		o.ApprovalTTL = 24 * time.Hour
	}
	if o.ApprovalReuse <= 0 {
		o.ApprovalReuse = 10 * time.Minute
	}
	if o.ToolsTTL <= 0 {
		o.ToolsTTL = 5 * time.Minute
	}
	if o.MaxPackage <= 0 {
		o.MaxPackage = 20 << 20
	}
	if o.Notifier == nil {
		o.Notifier = noNotices{}
	}
	if o.Audit == nil {
		o.Audit = noAudit{}
	}
	s := &Service{o: o, tools: newToolCache(o.ToolsTTL), refreshes: conc.NewSingleflight[string, string](context.Background())}
	layers := []writ.Layer{writ.Log(o.Logger), writ.Validate(), s.commit()}
	s.install = writ.NewCommand("plugins.Install", writ.Func[InstallRequest, *plugin.Install](s.handleInstall), layers...)
	s.update = writ.NewCommand("plugins.UpdateInstall", writ.Func[UpdateRequest, *plugin.Install](s.handleUpdate), layers...)
	s.uninstall = writ.NewCommand("plugins.Uninstall", writ.Func[UninstallRequest, struct{}](s.handleUninstall), layers...)
	return s, nil
}

// commit runs a command in a transaction and tells the app's backend of
// the events of the aggregates it saved, in the same transaction.
func (s *Service) commit() writ.Middleware {
	return func(ctx context.Context, _ writ.Call, next func(context.Context) error) error {
		return s.o.Store.Tx(ctx, func(ctx context.Context) error {
			var c writ.Collector
			if err := next(writ.Collect(ctx, &c)); err != nil {
				return err
			}
			return s.notify(ctx, c.Take()...)
		})
	}
}

func (s *Service) now() time.Time { return s.o.Now().UTC() }

func (s *Service) policy(app string) (AppPolicy, error) {
	p, ok := s.o.Apps[app]
	if !ok {
		return AppPolicy{}, errs.Wrap(plugin.ErrForbidden, "unknown app "+app)
	}
	return p, nil
}

type noNotices struct{}

func (noNotices) Notify(context.Context, string, ...Notice) error { return nil }

type noAudit struct{}

func (noAudit) Record(context.Context, AuditEvent) error { return nil }

// audit records e, logging rather than failing when it cannot.
func (s *Service) audit(ctx context.Context, e AuditEvent) {
	if err := s.o.Audit.Record(ctx, e); err != nil {
		s.o.Logger.WarnContext(ctx, "audit event not recorded", slog.String("action", e.Action), slog.Any("error", err))
	}
}

// actorKind is the audit kind of a caller.
func actorKind(c Caller) string {
	if c.Agent != "" {
		return "agent"
	}
	return "user"
}
