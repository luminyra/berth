package berth

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/luminyra/berth/event"
	"github.com/luminyra/hail"
)

// Webhooks receives berth's webhooks to the app's backend: it verifies
// each with the secrets of the app's webhook in berth's configuration,
// decodes it and gives it to Install or Approval. A handler's error
// answers 500, and berth sends the webhook again later; a webhook-id
// already handled should then be dropped.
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
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := v.VerifyRequest(r)
		if err != nil {
			http.Error(rw, "invalid signature", http.StatusUnauthorized)
			return
		}
		typ, data, err := event.Decode(body)
		if err != nil {
			http.Error(rw, "invalid body", http.StatusBadRequest)
			return
		}
		id := r.Header.Get(hail.HeaderID)
		switch d := data.(type) {
		case event.Install:
			if w.Install != nil {
				err = w.Install(r.Context(), id, typ, d)
			}
		case event.Approval:
			if w.Approval != nil {
				err = w.Approval(r.Context(), id, typ, d)
			}
		}
		if err != nil {
			http.Error(rw, "not handled", http.StatusInternalServerError)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	}), nil
}
