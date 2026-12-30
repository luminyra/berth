package console_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/sdk/go/console"
)

func TestRejectInvalidInputsBeforeSending(t *testing.T) {
	for _, origin := range []string{"", "://", "http://example.com", "https://u:p@host", "https://host/prefix", "https://host?", "https://host#"} {
		if _, err := console.New(origin); err == nil {
			t.Errorf("accepted origin %q", origin)
		}
	}
	if _, err := console.NewWithClient("https://host", nil); err == nil {
		t.Fatal("accepted nil client")
	}
	for _, origin := range []string{"https://example.com/", "http://localhost", "http://[::1]:8888"} {
		if _, err := console.New(origin); err != nil {
			t.Error(err)
		}
	}
	c := fixture(t, nil)
	ctx := t.Context()
	for _, bad := range []string{"", "Bearer jwt", "a\nb", "a b", "sk_bad", "ward_sk_bad", "till_sk_bad", "berth_operator_key", "mk_bad"} {
		if _, err := c.Me(ctx, bad); err == nil {
			t.Errorf("accepted token %q", bad)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", "a%2fb", "a?b", "src:sync", "a\\b", "a#b"} {
		if err := c.RemoveSource(ctx, token, bad); err == nil {
			t.Errorf("accepted source ID %q", bad)
		}
		if _, err := c.ReviewVersion(ctx, token, &pluginv1.ReviewVersionRequest{PluginId: "clock", Version: bad}); err == nil {
			t.Errorf("accepted version %q", bad)
		}
	}
	if _, err := c.ImportPackage(ctx, token, nil); err == nil {
		t.Fatal("accepted nil upload")
	}
	if _, err := c.Enroll(ctx, token, " padded"); err == nil {
		t.Fatal("accepted whitespace")
	}
	if _, err := c.GetEnrollment(ctx, token, ""); err == nil {
		t.Fatal("accepted empty target")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Me(cancelled, token); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestSessionIsolationNoRedirectNoWriteRetry(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("sent a cookie from a previous user")
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "persisted", Path: "/"})
		switch calls.Add(1) {
		case 1:
			if r.Header.Get("Authorization") != "Bearer first" {
				t.Error("missing first session")
			}
			http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
		case 2:
			if r.Header.Get("Authorization") != "Bearer second" || r.URL.Path != "/v1/console/enrollments" {
				t.Error("unexpected session or route")
			}
			w.Header().Set("X-Request-Id", "trace-7")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"ALREADY_EXISTS","detail":"Already enrolled","details":[{"reason":"BERTH_ALREADY_ENROLLED"}],"status":200}`)
		default:
			t.Error("retried a write or followed a redirect")
		}
	}))
	defer s.Close()
	h := s.Client()
	h.Jar, _ = cookiejar.New(nil)
	c, err := console.NewWithClient(s.URL, h)
	if err != nil || h.Jar == nil || h.CheckRedirect != nil {
		t.Fatalf("NewWithClient changed original client or failed: %v", err)
	}
	_, err = c.Me(t.Context(), "first")
	var problem *console.Error
	if !errors.As(err, &problem) || problem.Status != 307 {
		t.Fatalf("redirect: %v", err)
	}
	_, err = c.Enroll(t.Context(), "second", "shop")
	if !errors.As(err, &problem) || problem.Status != 409 || problem.RequestID != "trace-7" ||
		problem.Code != "ALREADY_EXISTS" || problem.Detail != "Already enrolled" || len(problem.Details) != 1 {
		t.Fatalf("problem: %+v, %v", problem, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("sent %d requests", calls.Load())
	}
}

func TestMalformedResponses(t *testing.T) {
	for _, response := range []string{"", "null", "{} {}", "{", `{"appId":"` + strings.Repeat("x", 16<<20) + `"}`} {
		c := fixture(t, map[string]exchange{"GET /v1/console/me": {"", response, 200}})
		if user, err := c.Me(t.Context(), token); user != nil || err == nil {
			t.Fatalf("accepted invalid response of %d bytes", len(response))
		}
	}
}
