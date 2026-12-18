// Package audit records berth's audit trail with wake, one stream per app,
// hash-chained.
package audit

import (
	"context"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/wake"
)

// Wake records audit events in a wake recorder.
type Wake struct{ R *wake.Recorder }

var _ plugins.Audit = Wake{}

func kind(k string) wake.Kind {
	switch k {
	case "agent":
		return wake.Agent
	case "service":
		return wake.Service
	case "system":
		return wake.System
	}
	return wake.User
}

func outcome(o string) wake.Outcome {
	switch o {
	case "denied":
		return wake.Denied
	case "failed":
		return wake.Failed
	case "pending":
		return wake.Pending
	}
	return wake.Success
}

// Record records e in the app's stream.
func (w Wake) Record(ctx context.Context, e plugins.AuditEvent) error {
	actor := wake.Actor{Kind: kind(e.ActorKind), ID: e.ActorID}
	if e.OnBehalfOf != "" && e.OnBehalfOf != e.ActorID {
		actor = actor.For(wake.Principal{Kind: wake.User, ID: e.OnBehalfOf})
	}
	_, err := w.R.Record(ctx, wake.Event{
		Stream: "app:" + e.App, Actor: actor, Action: e.Action, Outcome: outcome(e.Outcome), Reason: e.Reason,
		Resource: wake.Resource{Type: e.Resource, ID: e.ResourceID, Parent: wake.Ref{Type: "app", ID: e.App}}, Attrs: e.Attrs,
	})
	return err
}

// Query reads an app's audit trail.
func (w Wake) Query(ctx context.Context, app string, q wake.Query) (wake.Page, error) {
	q.Stream = "app:" + app
	return w.R.Query(ctx, q)
}
