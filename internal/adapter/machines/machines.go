// Package machines finds who owns a machine that calls berth, such as an
// AI agent, from ward, for calls whose identity does not say: those that a
// gateway authenticated, whose headers carry no owner.
package machines

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/memo"
	machinev1 "github.com/luminyra/ward/api/gen/go/ward/machine/v1"
	ward "github.com/luminyra/ward/sdk/go"
)

// Owner is a machine's owner and organization.
type Owner struct {
	User string
	Org  string
}

// Ward looks machines up with the apps' secret keys, cached.
type Ward struct {
	client *ward.Client
	cache  *memo.Cache[[2]string, Owner]
}

// New looks machines up through client, keeping answers for ttl.
func New(client *ward.Client, ttl time.Duration) (*Ward, error) {
	w := &Ward{client: client}
	c, err := memo.New(memo.Config[[2]string, Owner]{Capacity: 10000, TTL: ttl, Loader: w.load})
	if err != nil {
		return nil, err
	}
	w.cache = c
	return w, nil
}

func (w *Ward) load(ctx context.Context, keys [][2]string) (map[[2]string]Owner, error) {
	out := make(map[[2]string]Owner, len(keys))
	for _, key := range keys {
		app, err := w.client.App(key[0])
		if err != nil {
			return nil, err
		}
		m, err := app.Machines.GetMachine(ctx, &machinev1.GetMachineRequest{MachineId: key[1]})
		if err != nil {
			return nil, err
		}
		out[key] = Owner{User: m.GetOwnerUserId(), Org: m.GetOrganizationId()}
	}
	return out, nil
}

// Owner returns the owner of an app's machine.
func (w *Ward) Owner(ctx context.Context, app, machine string) (Owner, error) {
	o, found, err := w.cache.Get(ctx, [2]string{app, machine})
	if err == nil && !found {
		err = errors.New("ward knows no machine " + machine)
	}
	return o, err
}
