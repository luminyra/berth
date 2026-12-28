package rpc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/seal"
)

type offlineEnrollmentStore struct{}

func (offlineEnrollmentStore) Enrolled(context.Context, string, string) (bool, error) {
	return false, errors.New("offline")
}
func (offlineEnrollmentStore) Enroll(context.Context, string, string, string, string) (bool, error) {
	return false, errors.New("offline")
}

func TestEnrollmentFailureIsClosedAndStaticAppsAreIndependent(t *testing.T) {
	a := Auth{Apps: []string{"control", "pending"}, Enrollments: Enrollments{Issuer: "ward", Pending: map[string]bool{"pending": true}, Store: offlineEnrollmentStore{}}, ConsoleRoles: map[string]ConsoleRoles{"control": {EnrollmentTargets: []string{"pending"}}}}
	if err := a.requireApp(t.Context(), "pending"); !errors.Is(err, errEnrollmentUnavailable) {
		t.Fatal(err)
	}
	if err := a.requireApp(t.Context(), "control"); err != nil {
		t.Fatal(err)
	}
	bridge := context.WithValue(t.Context(), bridgeKey{}, &seal.Claims{Tenant: "pending"})
	if _, err := a.Page(bridge); !errors.Is(err, errEnrollmentUnavailable) {
		t.Fatal(err)
	}
	u := consoleUser{App: "control", User: "operator", CanEnroll: true}
	for _, tc := range []struct {
		method, query, body string
		want                int
	}{
		{"GET", "?app_id=pending", "", 503}, {"POST", "", "{\"app_id\":\"pending\"}", 503},
		{"POST", "", "{\"app_id\":\"pending\",\"app_id\":\"pending\"}", 400}, {"POST", "", "{\"app_id\":\"pending\",\"secret_key\":\"unused\"}", 400},
		{"POST", "?app_id=pending", "{\"app_id\":\"pending\"}", 400}, {"GET", "?app_id=pending&app_id=other", "", 400},
		{"POST", "", "{}", 400}, {"PATCH", "?app_id=pending", "", 405}, {"DELETE", "?app_id=pending", "", 405},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, "/v1/console/enrollments"+tc.query, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.enrollment(w, r, u)
		if w.Code != tc.want {
			t.Fatalf("%s %s -> %d, want %d", tc.method, tc.query, w.Code, tc.want)
		}
		if w.Code == http.StatusServiceUnavailable && strings.Contains(w.Body.String(), "offline") {
			t.Fatal("database details exposed")
		}
	}
}
