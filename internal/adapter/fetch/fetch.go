// Package fetch reads registries and packages over HTTP, guarded against
// requests to private networks by trans.Guard.
package fetch

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/luminyra/berth/internal/application/plugins"
)

// HTTP reads URLs with a guarded client.
type HTTP struct{ Client *http.Client }

var _ plugins.Fetcher = HTTP{}

func (h HTTP) Get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, application/octet-stream;q=0.9, */*;q=0.5")
	res, err := h.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", req.URL.Redacted(), res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", req.URL.Redacted(), limit)
	}
	return b, nil
}
