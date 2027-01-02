package plugins

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
)

// maxMarketPage is the most plugins a page of the market has.
const maxMarketPage = 100

// maxPreview bounds the text of a file that a user reads in the market.
const maxPreview = 256 << 10

// MarketQuery selects plugins of the market.
type MarketQuery struct {
	// Runtime lists one runtime's plugins. Empty lists all but content
	// plugins, which older clients do not know.
	Runtime plugin.Runtime
	Origin  plugin.Origin
	// Query is a part of the name or the summary.
	Query string
	// Limit bounds a page. 0 is the default of content plugins, and lists
	// all of the others.
	Limit  int
	Cursor string
}

// ListPlugins lists the plugins the caller's app offers, and the cursor of
// the next page.
func (s *Service) ListPlugins(ctx context.Context, c Caller, q MarketQuery) ([]plugin.Plugin, string, error) {
	query, err := plugin.CheckText("query", q.Query, 100, false)
	if err != nil {
		return nil, "", err
	}
	if q.Limit < 0 || q.Limit > maxMarketPage {
		return nil, "", plugin.Invalid("page_size", "must be 1 to 100")
	}
	pos, err := readCursor("page_token", q.Cursor, c.App, "plugins", string(q.Runtime), string(q.Origin), query)
	if err != nil {
		return nil, "", err
	}
	if q.Runtime == plugin.ContentOnly {
		limit := q.Limit
		if limit == 0 {
			limit = marketPage
		}
		rows, err := s.o.Store.Offers(ctx, OfferFilter{PageFilter: pos.filter(limit), App: c.App, Origin: q.Origin, Query: query})
		if err != nil {
			return nil, "", err
		}
		rows, next, err := pageOf(rows, limit, pos, func(o Offer) (time.Time, string) { return o.At, o.Plugin.ID })
		out := make([]plugin.Plugin, len(rows))
		for i, o := range rows {
			out[i] = o.Plugin
		}
		return out, next, err
	}
	if q.Origin != "" {
		return nil, "", nil // only content plugins have publishers
	}
	all, err := s.o.Store.Plugins(ctx)
	if err != nil {
		return nil, "", err
	}
	has := func(text string) bool { return strings.Contains(strings.ToLower(text), strings.ToLower(query)) }
	var out []plugin.Plugin
	for _, p := range all {
		if p.ID <= pos.ID || q.Runtime != "" && p.Runtime != q.Runtime || query != "" && !has(p.Name) && !has(p.Summary) {
			continue
		}
		if _, v, err := s.offered(ctx, c.App, p.ID); err == nil {
			p.Latest = v.Version
			out = append(out, p)
		}
		if q.Limit > 0 && len(out) > q.Limit {
			break
		}
	}
	if q.Limit == 0 {
		return out, "", nil
	}
	// These are listed by ID. Their cursor has a time only since every cursor
	// has one.
	return pageOf(out, q.Limit, pos, func(p plugin.Plugin) (time.Time, string) { return time.Unix(1, 0), p.ID })
}

// PreviewFile returns the start of a text file of the version of a content
// plugin that the caller would install, and whether it goes on.
func (s *Service) PreviewFile(ctx context.Context, c Caller, pluginID, name string) (string, bool, error) {
	_, v, err := s.GetPlugin(ctx, c, pluginID)
	if err != nil {
		return "", false, err
	}
	if f, ok := v.Manifest.File(name); ok && !f.Text() {
		return "", false, plugin.Invalid("path", "is not a text file")
	}
	_, data, err := s.contentFile(ctx, v, name)
	if err != nil {
		return "", false, err
	}
	if len(data) <= maxPreview {
		return string(data), false, nil
	}
	end := maxPreview
	for end > 0 && !utf8.RuneStart(data[end]) {
		end--
	}
	return string(data[:end]), true, nil
}

// Contents lists the versions of the content plugins that the calling machine
// may read: those its owner installed, enabled and allowed it, which the app
// offers, at an approved version, and that are not suspended.
func (s *Service) Contents(ctx context.Context, c Caller) ([]plugin.Version, error) {
	if c.Agent == "" {
		return nil, errs.Wrap(plugin.ErrForbidden, "only machines read contents")
	}
	if c.User == "" {
		return nil, nil
	}
	installs, err := s.o.Store.Installs(ctx, c.App, Owner{Scope: plugin.UserScope, ID: c.User})
	if err != nil {
		return nil, err
	}
	installs = slices.DeleteFunc(installs, func(in *plugin.Install) bool { return !in.Serves(c.Agent) })
	list, err := s.served(ctx, c.App, installs)
	if err != nil {
		return nil, err
	}
	var out []plugin.Version
	for _, sv := range list {
		if sv.version.Manifest.Runtime == plugin.ContentOnly {
			out = append(out, sv.version)
		}
	}
	return out, nil
}

// ContentFiles returns a version that Contents lists with its files. A digest
// that is not the version's is a conflict: the install moved on.
func (s *Service) ContentFiles(ctx context.Context, c Caller, pluginID, digest string) (plugin.Version, []plugin.FileData, error) {
	list, err := s.Contents(ctx, c)
	if err != nil {
		return plugin.Version{}, nil, err
	}
	i := slices.IndexFunc(list, func(v plugin.Version) bool { return v.PluginID == pluginID })
	if i < 0 {
		return plugin.Version{}, nil, plugin.ErrNotFound
	}
	v := list[i]
	if digest != "" && digest != v.PackageDigest {
		return plugin.Version{}, nil, plugin.ErrConflict
	}
	files, err := s.contentFiles(ctx, v)
	return v, files, err
}
