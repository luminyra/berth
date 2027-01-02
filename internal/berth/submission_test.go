package berth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Only the routes that take a content plugin's package take more than 4 MiB.
func TestSubmissionLimit(t *testing.T) {
	handler := limitGatewayBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	}))
	const ordinary, submission = 4 << 20, 6 << 20
	for _, tc := range []struct {
		method, path string
		limit        int
	}{
		{"POST", "/v1/publisher/submissions", submission},
		{"POST", "/v1/publisher/submissions:check", submission},
		{"POST", "/v1/console/app/official", submission},
		{"POST", "/v1/admin/app/official", submission},
		{"PUT", "/v1/publisher/submissions", ordinary},
		{"POST", "/v1/publisher/submissions/", ordinary},
		{"POST", "/v1/publisher/submissions/x/versions/1.0.0:withdraw", ordinary},
		{"PUT", "/v1/publisher", ordinary},
		{"PUT", "/v1/console/app/market", ordinary},
		{"POST", "/v1/installs", ordinary},
	} {
		for _, chunked := range []bool{false, true} {
			for size, want := range map[int]int{tc.limit: http.StatusOK, tc.limit + 1: http.StatusRequestEntityTooLarge} {
				req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(strings.Repeat(" ", size)))
				if chunked {
					req.ContentLength = -1
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != want {
					t.Errorf("%s %s, %d bytes, chunked %v: status %d, want %d", tc.method, tc.path, size, chunked, rec.Code, want)
				}
			}
		}
	}
}
