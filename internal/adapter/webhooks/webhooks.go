// Package webhooks sends berth's events through hail: notices to each
// app's backend, and app events to the remote and hosted plugins subscribing to
// them. Both are enqueued in the transaction of the change they tell of.
package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/hail"
)

// Tenants of the queue: an app's backend, or one install's plugin hook.
const (
	appTenant    = "app:"
	hookTenant   = "hook:"
	hostedTenant = "hosted:"
)

// Queue enqueues webhooks.
type Queue struct{ Q *hail.Queue }

var (
	_ plugins.Notifier = Queue{}
	_ plugins.Hooks    = Queue{}
)

// Notify enqueues notices for an app's backend.
func (q Queue) Notify(ctx context.Context, app string, notices ...plugins.Notice) error {
	events := make([]hail.Event, len(notices))
	for i, n := range notices {
		events[i] = hail.Event{ID: n.ID, Tenant: appTenant + app, Key: n.Key, Type: n.Type, Payload: n.Payload}
	}
	return q.Q.Enqueue(ctx, nil, events...)
}

// Deliver enqueues app events for the plugins of installs.
func (q Queue) Deliver(ctx context.Context, ds ...plugins.HookDelivery) error {
	events := make([]hail.Event, len(ds))
	for i, d := range ds {
		prefix := hookTenant
		if d.Hosted {
			prefix = hostedTenant
		}
		events[i] = hail.Event{Tenant: prefix + d.InstallID, Key: d.InstallID, Type: d.Type, Payload: d.Payload}
	}
	return q.Q.Enqueue(ctx, nil, events...)
}

// Send routes by the queue tenant only, never by the plugin's URL or
// payload. Do not include plugin errors (which may echo data) in queue logs.
func Send(remote hail.Handler, hosted func(context.Context, string, json.RawMessage) error) hail.Handler {
	return func(ctx context.Context, d hail.Delivery) error {
		id, ok := strings.CutPrefix(d.Event.Tenant, hostedTenant)
		if !ok {
			return remote(ctx, d)
		}
		if err := hosted(ctx, id, d.Event.Payload); err != nil {
			return errors.New("hosted event delivery failed")
		}
		return nil
	}
}

// AppEndpoint is an app backend's webhook.
type AppEndpoint struct {
	URL     string
	Secrets []hail.Secret
}

// Hook is an install's plugin hook, as the resolver finds it.
type Hook struct {
	URL    string
	Secret string // opened
	Events []string
}

// Resolver finds the endpoint of each tenant: an app's from the
// configuration, an install's from its plugin's manifest.
type Resolver struct {
	Apps map[string]AppEndpoint
	// Hook returns an install's hook, or hail.ErrNoEndpoint when it has
	// none any more.
	Hook func(ctx context.Context, installID string) (Hook, error)
}

// Resolve implements hail.Resolver.
func (r Resolver) Resolve(ctx context.Context, tenant string) (hail.Endpoint, error) {
	if id, ok := strings.CutPrefix(tenant, hostedTenant); ok && id != "" {
		// Hail requires a nonempty endpoint. Send dispatches this tenant
		// in process and rechecks the subscription on each attempt.
		return hail.Endpoint{URL: "berth:hosted"}, nil
	}
	if app, ok := strings.CutPrefix(tenant, appTenant); ok {
		ep, ok := r.Apps[app]
		if !ok || ep.URL == "" {
			return hail.Endpoint{}, hail.ErrNoEndpoint
		}
		return hail.Endpoint{URL: ep.URL, Secrets: ep.Secrets}, nil
	}
	if id, ok := strings.CutPrefix(tenant, hookTenant); ok && r.Hook != nil {
		h, err := r.Hook(ctx, id)
		if err != nil {
			return hail.Endpoint{}, err
		}
		secret, err := hail.ParseSecret(h.Secret)
		if err != nil {
			return hail.Endpoint{}, errors.Join(hail.ErrNoEndpoint, err)
		}
		return hail.Endpoint{URL: h.URL, Secrets: []hail.Secret{secret}, Types: h.Events}, nil
	}
	return hail.Endpoint{}, hail.ErrNoEndpoint
}
