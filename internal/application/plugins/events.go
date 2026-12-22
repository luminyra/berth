package plugins

import (
	"context"
	"encoding/json"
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
)

// notify tells the apps' backends of domain events, in the transaction of
// ctx.
func (s *Service) notify(ctx context.Context, events ...writ.Event) error {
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
	App  string
	Type string
	// ID identifies it to the plugins, which drop one they had.
	ID string
	// Users are the users it concerns: their installs, and those of Org,
	// get it.
	Users []string
	Org   string
	Data  json.RawMessage
}

// Validate checks the event.
func (e AppEvent) Validate() error {
	return veto.All(
		veto.Field("type", e.Type, veto.Required, veto.MaxRunes(128)),
		veto.Field("users", len(e.Users), veto.Max(100)),
		veto.Field("data", len(e.Data), veto.Max(64<<10)),
	)
}

// PublishEvent delivers an app event to the installs that subscribe to
// it, and returns how many it was queued for. Each delivery is a webhook
// signed with the plugin's hook secret, queued in one transaction.
// Hosted plugins take no events yet. It returns the event's ID.
func (s *Service) PublishEvent(ctx context.Context, e AppEvent) (string, int, error) {
	if e.ID == "" {
		e.ID = s.o.IDs.New()
	}
	n, err := s.publish(ctx, e)
	return e.ID, n, err
}

func (s *Service) publish(ctx context.Context, e AppEvent) (int, error) {
	if err := e.Validate(); err != nil {
		return 0, errs.Wrap(plugin.ErrInvalid, err.Error(), errs.Public.Attr(err.Error()))
	}
	if !plugin.ValidEvent(e.Type) || strings.HasSuffix(e.Type, "*") {
		return 0, plugin.Invalid("type", "must be an event type, such as message.created")
	}
	if len(e.Data) > 0 && !json.Valid(e.Data) {
		return 0, plugin.Invalid("data", "must be JSON")
	}
	if s.o.Hooks == nil {
		return 0, nil
	}
	var owners []Owner
	for _, u := range e.Users {
		owners = append(owners, Owner{Scope: plugin.UserScope, ID: u})
	}
	if e.Org != "" {
		owners = append(owners, Owner{Scope: plugin.OrgScope, ID: e.Org})
	}
	if len(owners) == 0 {
		return 0, nil
	}
	installs, err := s.o.Store.Installs(ctx, e.App, owners...)
	if err != nil {
		return 0, err
	}
	payload, err := json.Marshal(map[string]any{"id": e.ID, "type": e.Type, "app_id": e.App, "users": e.Users, "organization_id": e.Org, "data": json.RawMessage(orEmpty(e.Data))})
	if err != nil {
		return 0, err
	}
	installs = slices.DeleteFunc(installs, func(in *plugin.Install) bool { return !in.Enabled })
	n := 0
	err = s.o.Store.Tx(ctx, func(ctx context.Context) error {
		list, err := s.served(ctx, e.App, installs)
		if err != nil {
			return err
		}
		var deliveries []HookDelivery
		for _, sv := range list {
			hooks := sv.version.Manifest.Hooks
			if hooks == nil || !subscribes(hooks.Events, e.Type) {
				continue
			}
			deliveries = append(deliveries, HookDelivery{
				InstallID: sv.install.ID(), PluginID: sv.install.PluginID, Version: sv.install.Version, URL: hooks.URL, Secret: sv.version.HookSecret,
				Type: e.Type, Payload: payload,
			})
		}
		n = len(deliveries)
		return s.o.Hooks.Deliver(ctx, deliveries...)
	})
	return n, err
}

func orEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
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

// Hook is where an install's plugin takes app events.
type Hook struct {
	URL    string
	Secret string // opened
	Events []string
}

// HookOf returns the hook of an install, at the version it runs, for the
// dispatcher of app events. It fails with ErrNotFound when the install is
// gone, disabled, or its plugin no longer takes events.
func (s *Service) HookOf(ctx context.Context, installID string) (Hook, error) {
	in, err := s.o.Store.Install(ctx, installID)
	if err != nil {
		return Hook{}, err
	}
	v, err := s.o.Store.Version(ctx, in.PluginID, in.Version)
	if err != nil {
		return Hook{}, err
	}
	if !in.Enabled || !v.Installable() || v.Manifest.Hooks == nil || v.HookSecret == "" {
		return Hook{}, plugin.ErrNotFound
	}
	secret, err := s.o.Sealer.Open(v.HookSecret, "hook:"+v.Manifest.ID+"@"+v.Manifest.Version)
	if err != nil {
		return Hook{}, err
	}
	return Hook{URL: v.Manifest.Hooks.URL, Secret: secret, Events: v.Manifest.Hooks.Events}, nil
}
