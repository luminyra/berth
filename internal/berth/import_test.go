package berth

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/trans/rest"
)

type packageReceiver struct {
	pluginv1.UnimplementedAdminServiceServer
	size int
}

func (s *packageReceiver) ImportPackage(_ context.Context, req *pluginv1.ImportPackageRequest) (*pluginv1.Version, error) {
	s.size = len(req.GetTarball())
	return &pluginv1.Version{}, nil
}

func TestConsolePackageLimit(t *testing.T) {
	receiver := new(packageReceiver)
	gw := rest.New(nil, gatewayOptions())
	if err := pluginv1.RegisterAdminServiceTrans(gw, receiver); err != nil {
		t.Fatal(err)
	}
	// The operator's console session maps to the admin RPC binding.
	handler := limitGatewayBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.Replace(r.URL.Path, "/v1/console/", "/v1/admin/", 1)
		gw.ServeHTTP(w, r)
	}))
	const upload = "/v1/console/plugins:import"
	for _, tc := range []struct {
		path    string
		mib     int
		chunked bool
		want    int
	}{
		{upload, 20, false, http.StatusOK},
		{upload, 21, false, http.StatusRequestEntityTooLarge},
		{"/v1/console/plugins:addRemote", 3, false, http.StatusRequestEntityTooLarge},
		{"/v1/admin/plugins:import", 3, true, http.StatusRequestEntityTooLarge},
	} {
		receiver.size = 0
		size := tc.mib << 20
		body := `{"tarball":"` + base64.StdEncoding.EncodeToString(make([]byte, size)) + `"}`
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tc.chunked {
			req.ContentLength = -1
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		wantSize := 0
		if tc.want == http.StatusOK {
			wantSize = size
		}
		if rec.Code != tc.want || receiver.size != wantSize {
			t.Fatalf("%s, %d MiB: status %d, received %d bytes, body %s", tc.path, tc.mib, rec.Code, receiver.size, rec.Body.String())
		}
	}
}
