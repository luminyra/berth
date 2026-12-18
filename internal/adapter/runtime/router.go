// Package runtime sends each plugin's calls to its runtime: hosted cells or
// a remote MCP server.
package runtime

import (
	"context"
	"encoding/json"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
)

// Router is a plugins.Runtime over the two runtimes. Hosted is nil when
// berth runs no hosted plugins.
type Router struct {
	Hosted plugins.Runtime
	Remote plugins.Runtime
}

var _ plugins.Runtime = Router{}

func (r Router) pick(t plugins.Target) (plugins.Runtime, error) {
	switch t.Manifest.Runtime {
	case plugin.Hosted:
		if r.Hosted != nil {
			return r.Hosted, nil
		}
	case plugin.Remote:
		if r.Remote != nil {
			return r.Remote, nil
		}
	}
	return nil, errs.Wrap(plugin.ErrUnsupported, "no runtime runs "+string(t.Manifest.Runtime)+" plugins here",
		errs.Public.Attr("This server does not run that kind of plugin."))
}

// Tools lists a plugin's tools from its runtime.
func (r Router) Tools(ctx context.Context, t plugins.Target) ([]plugin.Tool, error) {
	rt, err := r.pick(t)
	if err != nil {
		return nil, err
	}
	return rt.Tools(ctx, t)
}

// Call runs a tool on its runtime.
func (r Router) Call(ctx context.Context, t plugins.Target, tool string, args json.RawMessage) (*dock.Result, error) {
	rt, err := r.pick(t)
	if err != nil {
		return nil, err
	}
	return rt.Call(ctx, t, tool, args)
}
