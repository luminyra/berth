package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/hail"
)

func TestSendRoutesByTenantAndRedactsPluginErrors(t *testing.T) {
	const payload = `{"installId":"other","data":"private"}`
	remoteErr := errors.New("remote unavailable")
	pluginErr := errors.New("plugin echoed: " + payload)
	send := Send(func(_ context.Context, d hail.Delivery) error {
		if d.Event.Tenant != "hook:remote" {
			t.Fatalf("sent %q to remote endpoint", d.Event.Tenant)
		}
		return remoteErr
	}, func(_ context.Context, id string, data json.RawMessage) error {
		if id != "local" || string(data) != payload {
			t.Fatalf("hosted delivery to %q with %s", id, data)
		}
		return pluginErr
	})

	d := hail.Delivery{
		Event:    hail.Event{Tenant: "hosted:local", Payload: []byte(payload)},
		Endpoint: hail.Endpoint{URL: "https://remote.test/hook"},
	}
	if err := send(t.Context(), d); err == nil || errors.Is(err, pluginErr) || strings.Contains(err.Error(), "private") {
		t.Fatalf("expected a redacted delivery failure, got %v", err)
	}
	d.Event.Tenant = "hook:remote"
	d.Endpoint.URL = "berth:hosted"
	if err := send(t.Context(), d); !errors.Is(err, remoteErr) {
		t.Fatalf("remote delivery error: %v", err)
	}
}

func TestResolveDistinguishesInvalidSecretFromRetryableLookup(t *testing.T) {
	unavailable := errors.New("store unavailable")
	r := Resolver{Hook: func(_ context.Context, id string) (Hook, error) {
		switch id {
		case "broken":
			return Hook{URL: "https://remote.test/hook", Secret: "invalid"}, nil
		default:
			return Hook{}, unavailable
		}
	}}
	if _, err := r.Resolve(t.Context(), "hook:broken"); !errors.Is(err, hail.ErrNoEndpoint) {
		t.Fatalf("invalid secret should discard the event, got %v", err)
	}
	if _, err := r.Resolve(t.Context(), "hook:pending"); !errors.Is(err, unavailable) || errors.Is(err, hail.ErrNoEndpoint) {
		t.Fatalf("temporary lookup failure should retain the event, got %v", err)
	}
}
