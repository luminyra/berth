package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
	"github.com/luminyra/writ"
)

// Notice types, which the app's backend receives as webhooks.
const (
	NoticeInstallCreated    = "install.created"
	NoticeInstallChanged    = "install.changed"
	NoticeInstallRemoved    = "install.removed"
	NoticeApprovalRequested = "approval.requested"
	NoticeApprovalDecided   = "approval.decided"

	NoticeSubmissionReviewed = "submission.reviewed"
	NoticePluginSuspended    = "plugin.suspended"
)

// notify tells the apps' backends of domain events, in the transaction of
// ctx.
func (s *Service) notify(ctx context.Context, events ...writ.Event) error {
	if s.o.Notifier == nil || len(events) == 0 {
		return nil
	}
	byApp := map[string][]Notice{}
	var order []string
	for _, e := range events {
		var app, typ string
		switch e := e.(type) {
		case *plugin.Installed:
			app, typ = e.App, NoticeInstallCreated
		case *plugin.InstallChanged:
			app, typ = e.App, NoticeInstallChanged
		case *plugin.Uninstalled:
			app, typ = e.App, NoticeInstallRemoved
		case *plugin.ApprovalRequested:
			app, typ = e.App, NoticeApprovalRequested
		case *plugin.ApprovalDecided:
			app, typ = e.App, NoticeApprovalDecided
		case *plugin.SubmissionReviewed:
			app, typ = e.App, NoticeSubmissionReviewed
		case *plugin.PluginSuspended:
			app, typ = e.App, NoticePluginSuspended
		default:
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		body, err := json.Marshal(map[string]any{"type": typ, "data": json.RawMessage(data)})
		if err != nil {
			return err
		}
		if _, ok := byApp[app]; !ok {
			order = append(order, app)
		}
		byApp[app] = append(byApp[app], Notice{ID: s.o.IDs.New(), Type: typ, Key: e.AggregateID(), Payload: body})
	}
	for _, app := range order {
		if err := s.o.Notifier.Notify(ctx, app, byApp[app]...); err != nil {
			return err
		}
	}
	return nil
}

// AppEvent is something that happened in the app, which its backend
// publishes for the plugins that take it.
type AppEvent struct {
	App  string `json:"app_id"`
	Type string `json:"type"`
	// ID identifies it to the plugins, which drop one they had.
	ID string `json:"id"`
	// Users are the users it concerns: their installs, and those of Org,
	// get it.
	Users []string        `json:"users"`
	Org   string          `json:"organization_id"`
	Data  json.RawMessage `json:"data"`
}

// Validate checks the event.
func (e AppEvent) Validate() error {
	return veto.All(
		veto.Field("type", e.Type, veto.Required, veto.MaxRunes(128)),
		veto.Field("users", len(e.Users), veto.Max(100)),
		veto.Field("data", len(e.Data), veto.Max(64<<10)),
	)
}

// PublishEventRequest publishes an app event to subscribed installs.
type PublishEventRequest struct {
	Event AppEvent
}

// Validate checks the event payload and type.
func (r PublishEventRequest) Validate() error {
	if err := r.Event.Validate(); err != nil {
		return errs.Wrap(plugin.ErrInvalid, err.Error(), errs.Public.Attr(err.Error()))
	}
	if !plugin.ValidEvent(r.Event.Type) || strings.HasSuffix(r.Event.Type, "*") {
		return plugin.Invalid("type", "must be an event type, such as message.created")
	}
	if len(r.Event.Data) > 0 && !json.Valid(r.Event.Data) {
		return plugin.Invalid("data", "must be JSON")
	}
	return nil
}

// PublishedEvent is the outcome of PublishEvent.
type PublishedEvent struct {
	ID     string
	Queued int
}

// DeliverHostedRequest delivers one queued app event to a hosted install.
type DeliverHostedRequest struct {
	InstallID string
	Payload   json.RawMessage
}

// Validate checks the request.
func (r DeliverHostedRequest) Validate() error {
	return veto.Field("install_id", r.InstallID, veto.Required)
}

// PublishEvent delivers an app event to the installs that subscribe to
// it, returning its ID and the number queued. Hosted events and signed
// webhooks are enqueued in one transaction.
func (s *Service) PublishEvent(ctx context.Context, e AppEvent) (string, int, error) {
	res, err := s.commands().publishEvent.Handle(ctx, PublishEventRequest{Event: e})
	return res.ID, res.Queued, err
}

func (s *Service) handlePublishEvent(ctx context.Context, r PublishEventRequest) (PublishedEvent, error) {
	e := r.Event
	if e.ID == "" {
		e.ID = s.o.IDs.New()
	}
	if s.o.Hooks == nil {
		return PublishedEvent{ID: e.ID}, nil
	}
	var owners []Owner
	for _, u := range e.Users {
		owners = append(owners, Owner{Scope: plugin.UserScope, ID: u})
	}
	if e.Org != "" {
		owners = append(owners, Owner{Scope: plugin.OrgScope, ID: e.Org})
	}
	if len(owners) == 0 {
		return PublishedEvent{ID: e.ID}, nil
	}
	installs, err := s.o.Store.Installs(ctx, e.App, owners...)
	if err != nil {
		return PublishedEvent{ID: e.ID}, err
	}
	if len(e.Data) == 0 {
		e.Data = nil // An omitted payload is encoded as null.
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return PublishedEvent{ID: e.ID}, err
	}
	installs = slices.DeleteFunc(installs, func(in *plugin.Install) bool { return !in.Enabled })
	list, err := s.served(ctx, e.App, installs)
	if err != nil {
		return PublishedEvent{ID: e.ID}, err
	}
	var deliveries []HookDelivery
	for _, sv := range list {
		m := sv.version.Manifest
		events := m.Events
		if m.Runtime == plugin.Remote {
			if m.Hooks == nil {
				continue
			}
			events = m.Hooks.Events
		}
		if !subscribes(events, e.Type) {
			continue
		}
		deliveries = append(deliveries, HookDelivery{
			InstallID: sv.install.ID(), Hosted: m.Runtime == plugin.Hosted,
			Type: e.Type, Payload: payload,
		})
	}
	if err := s.o.Hooks.Deliver(ctx, deliveries...); err != nil {
		return PublishedEvent{ID: e.ID}, err
	}
	return PublishedEvent{ID: e.ID, Queued: len(deliveries)}, nil
}

// DeliverHosted rechecks the destination on every attempt. Uninstalled,
// disabled and no-longer-subscribed installs drop their queued events.
// Only the install ID in the queue selects the cell.
func (s *Service) DeliverHosted(ctx context.Context, installID string, payload json.RawMessage) error {
	_, err := s.commands().deliverHosted.Handle(ctx, DeliverHostedRequest{
		InstallID: installID, Payload: payload,
	})
	return err
}

func (s *Service) handleDeliverHosted(ctx context.Context, r DeliverHostedRequest) (struct{}, error) {
	var e AppEvent
	if err := json.Unmarshal(r.Payload, &e); err != nil {
		return struct{}{}, err
	}
	in, err := s.o.Store.Install(ctx, r.InstallID)
	if errors.Is(err, plugin.ErrNotFound) {
		return struct{}{}, nil
	}
	if err != nil {
		return struct{}{}, err
	}
	owner := in.Scope == plugin.UserScope && slices.Contains(e.Users, in.Owner) ||
		in.Scope == plugin.OrgScope && in.Owner == e.Org
	if !in.Enabled || e.App != in.App || !owner {
		return struct{}{}, nil
	}
	list, err := s.served(ctx, in.App, []*plugin.Install{in})
	if err != nil {
		return struct{}{}, err
	}
	if len(list) == 0 {
		return struct{}{}, nil
	}
	v := list[0].version
	if v.Manifest.Runtime != plugin.Hosted || !subscribes(v.Manifest.Events, e.Type) {
		return struct{}{}, nil
	}
	if s.o.HostedEvent == nil {
		return struct{}{}, plugin.ErrUnavailable
	}
	t, err := s.target(ctx, Caller{App: in.App}, in, v)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, s.o.HostedEvent(ctx, t, r.Payload)
}

// subscribes reports whether events take typ, exactly or by a prefix
// ending in ".*".
func subscribes(events []string, typ string) bool {
	return slices.ContainsFunc(events, func(e string) bool {
		if p, ok := strings.CutSuffix(e, "*"); ok {
			return strings.HasPrefix(typ, p)
		}
		return e == typ
	})
}
