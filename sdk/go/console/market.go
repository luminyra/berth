package console

import (
	"context"
	"net/http"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
)

// AddSource registers an operator-managed package source.
func (c *Client) AddSource(ctx context.Context, token string, req *pluginv1.AddSourceRequest) (*pluginv1.Source, error) {
	return call[pluginv1.Source](ctx, c, token, http.MethodPost, "sources", nil, req)
}

// ListSources returns the registry sources for this market.
func (c *Client) ListSources(ctx context.Context, token string) (*pluginv1.ListSourcesResponse, error) {
	return call[pluginv1.ListSourcesResponse](ctx, c, token, http.MethodGet, "sources", nil, nil)
}

// RemoveSource stops syncing a registry without deleting its versions.
func (c *Client) RemoveSource(ctx context.Context, token, sourceID string) error {
	_, err := call[struct{}](ctx, c, token, http.MethodDelete, route("sources/{}", sourceID), nil, nil)
	return err
}

// SyncSource requests an immediate sync and reports added and skipped entries.
func (c *Client) SyncSource(ctx context.Context, token, sourceID string) (*pluginv1.SyncSourceResponse, error) {
	return call[pluginv1.SyncSourceResponse](ctx, c, token, http.MethodPost, route("sources/{}:sync", sourceID), nil, struct{}{})
}

// ImportPackage uploads the raw npm tarball supplied in req.Tarball.
func (c *Client) ImportPackage(ctx context.Context, token string, req *pluginv1.ImportPackageRequest) (*pluginv1.Version, error) {
	return call[pluginv1.Version](ctx, c, token, http.MethodPost, "plugins:import", nil, req)
}

// AddRemotePlugin registers a remote MCP plugin version.
func (c *Client) AddRemotePlugin(ctx context.Context, token string, req *pluginv1.AddRemotePluginRequest) (*pluginv1.Version, error) {
	return call[pluginv1.Version](ctx, c, token, http.MethodPost, "plugins:addRemote", nil, req)
}

// ListCatalog includes plugins regardless of review state.
func (c *Client) ListCatalog(ctx context.Context, token string) (*pluginv1.ListCatalogResponse, error) {
	return call[pluginv1.ListCatalogResponse](ctx, c, token, http.MethodGet, "plugins", nil, nil)
}

// ListVersions returns the market's versions of a plugin.
func (c *Client) ListVersions(ctx context.Context, token, pluginID string) (*pluginv1.ListVersionsResponse, error) {
	return call[pluginv1.ListVersionsResponse](ctx, c, token, http.MethodGet, route("plugins/{}/versions", pluginID), nil, nil)
}

// ReviewVersion approves or rejects a plugin version.
func (c *Client) ReviewVersion(ctx context.Context, token string, req *pluginv1.ReviewVersionRequest) (*pluginv1.Version, error) {
	path := route("plugins/{}/versions/{}:review", req.GetPluginId(), req.GetVersion())
	return call[pluginv1.Version](ctx, c, token, http.MethodPost, path, nil, req)
}
