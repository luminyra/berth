package plugins

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
)

// Bounds of what people write about plugins, in characters.
const (
	maxPublisherName = 40
	maxPluginName    = 60
	maxSummary       = 200
	maxReleaseNote   = 2000
	maxNote          = 2000
)

// Bounds of a community publisher that no setting changes. Withdrawn and
// rejected versions count, so that nobody fills the store by submitting over
// and over.
const (
	maxVersions = 200 // of a plugin
	maxDaily    = 50  // versions in 24 hours
)

// shownVersions is how many versions of each plugin its publisher sees.
const shownVersions = 20

// marketPage is how many entries a page of a list about content plugins has.
const marketPage = 50

// Admin is who manages an app's content plugins: a user with the console's
// admin role, or the holder of one of the app's admin keys.
type Admin struct {
	App string
	// User is the signed-in user, empty for a key, and Key the key's name.
	User, Key string
}

func (a Admin) id() string { return cmpOr(a.User, a.Key) }

// auditAdmin records what an admin did.
func (s *Service) auditAdmin(ctx context.Context, a Admin, e AuditEvent) {
	e.App, e.ActorKind, e.ActorID, e.Outcome = a.App, "user", a.id(), "success"
	if a.User == "" {
		e.ActorKind = "service"
	}
	s.audit(ctx, e)
}

// person refuses callers that are no users: agents neither publish nor
// report.
func person(c Caller) error {
	if c.Agent != "" || c.User == "" {
		return errs.Wrap(plugin.ErrForbidden, "only a user publishes and reports plugins")
	}
	return nil
}

// refused is ErrForbidden with a message that says why.
func refused(message string) error {
	return errs.Wrap(plugin.ErrForbidden, message, errs.Public.Attr(message))
}

// PublisherStatus is what a user may submit, and as whom.
type PublisherStatus struct {
	// Publisher is the user's, with an empty ID when there is none.
	Publisher plugin.Publisher
	Settings  plugin.MarketSettings
}

// SavePublisherRequest makes the caller a community publisher or renames
// theirs.
type SavePublisherRequest struct {
	Caller Caller
	Name   string
}

// UpdatePublisherRequest verifies or suspends a community publisher. Nil
// fields stay.
type UpdatePublisherRequest struct {
	Admin               Admin
	PublisherID         string
	Verified, Suspended *bool
	Reason              string
	// Name is the one that the admin looked at. Verifying needs it: the mark
	// says who somebody is.
	Name string
}

// Validate checks the request.
func (r UpdatePublisherRequest) Validate() error {
	if r.Verified != nil && *r.Verified && r.Name == "" {
		return plugin.Invalid("expected_name", "must be the name that is verified")
	}
	return veto.Field("publisher_id", r.PublisherID, veto.Required)
}

// SetMarketSettingsRequest replaces an app's settings.
type SetMarketSettingsRequest struct {
	Admin    Admin
	Settings plugin.MarketSettings
}

// MarketSettings returns an app's settings, with the defaults of the limits
// it left out.
func (s *Service) MarketSettings(ctx context.Context, app string) (plugin.MarketSettings, error) {
	m, err := s.o.Store.MarketSettings(ctx, app)
	if err != nil {
		return m, err
	}
	return m.Settle()
}

// SetMarketSettings replaces an app's settings, if nobody else did since they
// were read.
func (s *Service) SetMarketSettings(ctx context.Context, r SetMarketSettingsRequest) (plugin.MarketSettings, error) {
	return s.commands().setMarketSettings.Handle(ctx, r)
}

func (s *Service) handleSetMarketSettings(ctx context.Context, r SetMarketSettingsRequest) (plugin.MarketSettings, error) {
	m, err := r.Settings.Settle()
	if err != nil {
		return m, err
	}
	if err := s.o.Store.SaveMarketSettings(ctx, r.Admin.App, m); err != nil {
		return m, err
	}
	m.Revision++
	s.auditAdmin(ctx, r.Admin, AuditEvent{Action: "market.update", Resource: "market", ResourceID: r.Admin.App, Attrs: map[string]any{
		"submissions_open": m.Open, "max_package_bytes": m.MaxPackage, "max_plugins_per_publisher": m.MaxPlugins,
		"max_pending_per_publisher": m.MaxPending, "reserved_words": m.ReservedWords, "script_modules": m.ScriptModules}})
	return m, nil
}

// Publisher returns what the caller may submit, and as whom.
func (s *Service) Publisher(ctx context.Context, c Caller) (PublisherStatus, error) {
	if err := person(c); err != nil {
		return PublisherStatus{}, err
	}
	m, err := s.MarketSettings(ctx, c.App)
	if err != nil {
		return PublisherStatus{}, err
	}
	p, err := s.publisherOf(ctx, c)
	return PublisherStatus{Publisher: p, Settings: m}, err
}

// publisherOf returns the caller's publisher, with an empty ID when there is
// none.
func (s *Service) publisherOf(ctx context.Context, c Caller) (plugin.Publisher, error) {
	p, err := s.o.Store.PublisherOf(ctx, c.App, c.User)
	if errors.Is(err, plugin.ErrNotFound) {
		return plugin.Publisher{}, nil
	}
	return p, err
}

// SavePublisher makes the caller a community publisher, or renames theirs.
func (s *Service) SavePublisher(ctx context.Context, r SavePublisherRequest) (plugin.Publisher, error) {
	return s.commands().savePublisher.Handle(ctx, r)
}

func (s *Service) handleSavePublisher(ctx context.Context, r SavePublisherRequest) (plugin.Publisher, error) {
	c := r.Caller
	if err := person(c); err != nil {
		return plugin.Publisher{}, err
	}
	name, err := publisherName("name", r.Name)
	if err != nil {
		return plugin.Publisher{}, err
	}
	status, err := s.Publisher(ctx, c)
	if err != nil {
		return plugin.Publisher{}, err
	}
	official, err := s.o.Store.OfficialNames(ctx, c.App)
	if err != nil {
		return plugin.Publisher{}, err
	}
	if why := status.Settings.Reserved(name, official); why != "" {
		return plugin.Publisher{}, plugin.Invalid("name", why)
	}
	now := s.now()
	p := status.Publisher
	if p.ID == "" {
		if !status.Settings.Open {
			return p, errClosed
		}
		p = plugin.Publisher{ID: s.o.IDs.New(), App: c.App, User: c.User, Name: name, CreatedAt: now, UpdatedAt: now}
		if err := s.o.Store.AddPublisher(ctx, p); err != nil {
			return p, err
		}
	} else {
		if p, err = s.o.Store.LockPublisher(ctx, c.App, p.ID); err != nil || p.Name == name {
			return p, err
		}
		if p.Suspended {
			return p, errSuspended
		}
		// The name is reviewed with a version, and everybody sees it with an
		// approved one. New versions wait for the lock on the publisher.
		pending, err := s.o.Store.PendingOf(ctx, p.ID)
		if err != nil {
			return p, err
		}
		if pending > 0 {
			return p, refused("A publisher keeps its name while a version waits for review. Withdraw it first.")
		}
		published, err := s.o.Store.PublishedBy(ctx, p.ID)
		if err != nil {
			return p, err
		}
		if slices.ContainsFunc(published, func(x plugin.Plugin) bool { return x.Latest != "" }) {
			return p, refused("A publisher with approved plugins keeps its name.")
		}
		// What an admin verified was the name before.
		p.Name, p.Verified, p.UpdatedAt = name, false, now
		if err := s.o.Store.SavePublisher(ctx, p); err != nil {
			return p, err
		}
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: "user", ActorID: c.User, Action: "publisher.save", Resource: "publisher",
		ResourceID: p.ID, Outcome: "success", Attrs: map[string]any{"name": p.Name, "verified": p.Verified}})
	return p, nil
}

var (
	errClosed    = refused("This app takes no submissions now.")
	errSuspended = refused("This publisher is suspended.")
)

func publisherName(field, name string) (string, error) {
	name, err := plugin.CheckName(field, name, 2, maxPublisherName)
	if err != nil {
		return "", err
	}
	if found := plugin.CheckListing([2]string{field, name}); len(found) > 0 {
		return "", plugin.Invalid(field, "has characters that do not show, or a secret")
	}
	return name, nil
}

// Publishers lists an app's publishers, newest first.
func (s *Service) Publishers(ctx context.Context, app, token string) ([]plugin.Publisher, string, error) {
	pos, err := readCursor("page_token", token, app, "publishers")
	if err != nil {
		return nil, "", err
	}
	rows, err := s.o.Store.Publishers(ctx, app, pos.filter(marketPage))
	if err != nil {
		return nil, "", err
	}
	return pageOf(rows, marketPage, pos, func(p plugin.Publisher) (time.Time, string) { return p.CreatedAt, p.ID })
}

// UpdatePublisher verifies or suspends a community publisher. Suspending it
// stops every install of its plugins at their next use.
func (s *Service) UpdatePublisher(ctx context.Context, r UpdatePublisherRequest) (plugin.Publisher, error) {
	return s.commands().updatePublisher.Handle(ctx, r)
}

func (s *Service) handleUpdatePublisher(ctx context.Context, r UpdatePublisherRequest) (plugin.Publisher, error) {
	reason, err := plugin.CheckText("reason", r.Reason, maxNote, true)
	if err != nil {
		return plugin.Publisher{}, err
	}
	p, err := s.o.Store.LockPublisher(ctx, r.Admin.App, r.PublisherID)
	if err != nil {
		return p, err
	}
	if p.Official {
		return p, refused("The official publisher cannot be changed.")
	}
	if r.Name != "" && r.Name != p.Name {
		return p, plugin.ErrConflict
	}
	next := p
	if r.Verified != nil {
		next.Verified = *r.Verified
	}
	if r.Suspended != nil {
		next.Suspended = *r.Suspended
	}
	if next == p {
		return p, nil
	}
	next.UpdatedAt = s.now()
	if err := s.o.Store.SavePublisher(ctx, next); err != nil {
		return p, err
	}
	s.auditAdmin(ctx, r.Admin, AuditEvent{Action: "publisher.update", Resource: "publisher", ResourceID: p.ID, Reason: reason,
		Attrs: map[string]any{"name": next.Name, "verified": next.Verified, "suspended": next.Suspended}})
	return next, nil
}

// ReportRequest reports a plugin to the app's admins.
type ReportRequest struct {
	Caller       Caller
	PluginID     string
	Reason, Note string
}

// Validate checks the request.
func (r ReportRequest) Validate() error {
	if !slices.Contains(plugin.ReportReasons, r.Reason) {
		return plugin.Invalid("reason", "must be malicious, privacy, infringement, broken or other")
	}
	return nil
}

// ResolveReportRequest closes an open report.
type ResolveReportRequest struct {
	Admin    Admin
	ReportID string
	Note     string
}

// Validate checks the request.
func (r ResolveReportRequest) Validate() error {
	return veto.Field("report_id", r.ReportID, veto.Required)
}

// Report reports a plugin that the caller may see: one the app offers, or
// one they have installed. A second report while the first is open changes
// nothing.
func (s *Service) Report(ctx context.Context, r ReportRequest) error {
	if err := person(r.Caller); err != nil {
		return err
	}
	if err := s.admit(ctx, r.Caller); err != nil {
		return err
	}
	_, err := s.commands().report.Handle(ctx, r)
	return err
}

func (s *Service) handleReport(ctx context.Context, r ReportRequest) (struct{}, error) {
	c := r.Caller
	note, err := plugin.CheckText("note", r.Note, maxNote, true)
	if err != nil {
		return struct{}{}, err
	}
	if _, _, err := s.GetPlugin(ctx, c, r.PluginID); errors.Is(err, plugin.ErrNotFound) {
		if _, err := s.o.Store.FindInstall(ctx, c.App, plugin.UserScope, c.User, r.PluginID); err != nil {
			return struct{}{}, err
		}
	} else if err != nil {
		return struct{}{}, err
	}
	rep := plugin.Report{ID: s.o.IDs.New(), App: c.App, PluginID: r.PluginID, User: c.User, Reason: r.Reason, Note: note, CreatedAt: s.now()}
	added, err := s.o.Store.AddReport(ctx, rep)
	if err != nil || !added {
		return struct{}{}, err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: "user", ActorID: c.User, Action: "report.create", Resource: "plugin",
		ResourceID: r.PluginID, Outcome: "success", Attrs: map[string]any{"report": rep.ID, "reason": r.Reason}})
	return struct{}{}, nil
}

// Reports lists what an app's users reported, newest first.
func (s *Service) Reports(ctx context.Context, app string, state plugin.ReportState, token string) ([]plugin.Report, string, error) {
	pos, err := readCursor("page_token", token, app, "reports", string(state))
	if err != nil {
		return nil, "", err
	}
	rows, err := s.o.Store.Reports(ctx, ReportFilter{PageFilter: pos.filter(marketPage), App: app, State: state})
	if err != nil {
		return nil, "", err
	}
	return pageOf(rows, marketPage, pos, func(r plugin.Report) (time.Time, string) { return r.CreatedAt, r.ID })
}

// ResolveReport closes an open report.
func (s *Service) ResolveReport(ctx context.Context, r ResolveReportRequest) (plugin.Report, error) {
	return s.commands().resolveReport.Handle(ctx, r)
}

func (s *Service) handleResolveReport(ctx context.Context, r ResolveReportRequest) (plugin.Report, error) {
	note, err := plugin.CheckText("note", r.Note, maxNote, true)
	if err != nil {
		return plugin.Report{}, err
	}
	rep, err := s.o.Store.Report(ctx, r.Admin.App, r.ReportID)
	if err != nil {
		return rep, err
	}
	rep.State, rep.ResolveNote, rep.ResolvedBy, rep.ResolvedAt = plugin.ReportResolved, note, r.Admin.id(), s.now()
	if err := s.o.Store.ResolveReport(ctx, rep); err != nil {
		return rep, err
	}
	s.auditAdmin(ctx, r.Admin, AuditEvent{Action: "report.resolve", Resource: "plugin", ResourceID: rep.PluginID, Reason: note,
		Attrs: map[string]any{"report": rep.ID}})
	return rep, nil
}
