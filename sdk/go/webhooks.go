package berth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/luminyra/berth/event"
	"github.com/luminyra/hail"
	"github.com/luminyra/resil"
)

// Webhooks receives berth's webhooks to the app's backend: it verifies
// each with the secrets of the app's webhook in berth's configuration,
// decodes it and gives it to Install or Approval. A handler's error
// answers 500, and berth sends the webhook again later; a webhook-id
// already handled should then be dropped. A body that does not decode, or
// an error marked with resil.Stop, is logged and answered 204, since berth
// would only send it again.
type Webhooks struct {
	// Secrets are the app's webhook secrets, whsec_..., every one berth
	// may sign with while one rotates.
	Secrets []string
	// Install receives install.created, install.changed and
	// install.removed.
	Install func(ctx context.Context, id string, typ event.Type, i event.Install) error
	// Approval receives approval.requested and approval.decided.
	Approval func(ctx context.Context, id string, typ event.Type, a event.Approval) error
}

// Handler returns the webhook endpoint, or an error for a secret that is
// not one.
func (w Webhooks) Handler() (http.Handler, error) {
	if len(w.Secrets) == 0 {
		return nil, errors.New("berth: Webhooks needs a secret")
	}
	v := hail.Verifier{}
	for _, s := range w.Secrets {
		secret, err := hail.ParseSecret(s)
		if err != nil {
			return nil, fmt.Errorf("berth: webhook secret: %w", err)
		}
		v.Secrets = append(v.Secrets, secret)
	}
	return &hail.Receiver{Verifier: v, Handle: w.handle, Logger: slog.With(slog.String("webhook", "berth"))}, nil
}

func (w Webhooks) handle(ctx context.Context, id string, body []byte) error {
	typ, data, err := event.Decode(body)
	if err != nil {
		// No retry makes the body readable.
		return resil.Stop(fmt.Errorf("berth: webhook body: %w", err))
	}
	switch d := data.(type) {
	case event.Install:
		if w.Install != nil {
			return w.Install(ctx, id, typ, d)
		}
	case event.Approval:
		if w.Approval != nil {
			return w.Approval(ctx, id, typ, d)
		}
	}
	return nil
}
