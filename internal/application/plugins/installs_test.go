package plugins

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
)

type offerStore struct {
	Store
	pin   string
	saved *plugin.Install
}

func (s *offerStore) AppPlugin(context.Context, string, string) (plugin.AppPlugin, bool, error) {
	return plugin.AppPlugin{Allowed: true, Pinned: s.pin}, true, nil
}

func (*offerStore) Plugin(context.Context, string) (plugin.Plugin, error) {
	return plugin.Plugin{ID: "notes", Latest: "2.0.0"}, nil
}

func (*offerStore) Version(_ context.Context, id, version string) (plugin.Version, error) {
	return plugin.Version{PluginID: id, Version: version, Review: plugin.Approved, Manifest: &plugin.Manifest{}}, nil
}

func (*offerStore) FindInstall(context.Context, string, plugin.Scope, string, string) (*plugin.Install, error) {
	return nil, plugin.ErrNotFound
}

func (s *offerStore) SaveInstall(_ context.Context, in *plugin.Install) error {
	s.saved = in
	return nil
}

func (*offerStore) New() string { return "install" }

func TestInstallBindsReviewedOffer(t *testing.T) {
	for _, tc := range []struct{ pin, expected, want string }{
		{"", "1.0.0", ""},
		{"1.0.0", "2.0.0", ""},
		{"1.0.0", "1.0.0", "1.0.0"},
		{"", "2.0.0", "2.0.0"},
		{"", "", "2.0.0"}, // Existing clients request the current offer.
	} {
		store := &offerStore{pin: tc.pin}
		s := Service{o: Options{Store: store, IDs: store, Now: time.Now, Audit: noAudit{}, Apps: map[string]AppPolicy{"app": {}}}}
		_, err := s.handleInstall(t.Context(), InstallRequest{
			Caller: Caller{App: "app", User: "user"}, PluginID: "notes", ExpectedVersion: tc.expected,
		})
		if tc.want == "" {
			if !errors.Is(err, plugin.ErrConflict) || store.saved != nil {
				t.Errorf("%+v: expected conflict without write, got %v, %v", tc, store.saved, err)
			}
		} else if err != nil || store.saved == nil || store.saved.Version != tc.want {
			t.Errorf("%+v: got %v, %v", tc, store.saved, err)
		}
	}
}

type signInStore struct {
	Store
	state AuthState
}

func (s signInStore) AuthState(context.Context, string) (AuthState, error) {
	return s.state, nil
}

func (s signInStore) TakeAuthState(context.Context, string) (AuthState, error) {
	return s.state, nil
}

// A return URL allowed when sign-in started may have been removed since.
func TestCallbackUsesCurrentReturnURLs(t *testing.T) {
	state := AuthState{App: "app", ReturnURL: "https://old.test/back", ExpiresAt: time.Now().Add(time.Minute)}
	s := Service{o: Options{
		Store: signInStore{state: state}, Sealer: noopSealer{}, Now: time.Now,
		Apps: map[string]AppPolicy{"app": {ReturnURLs: []string{"https://new.test/"}}},
	}}
	for _, r := range []ReturnAuthorizationRequest{{Failure: "access_denied"}, {Code: "code"}} {
		back, err := s.ReturnAuthorization(t.Context(), "state", r.Code, r.Failure)
		if err == nil || back != nil {
			t.Errorf("%+v: redirect %v, error %v", r, back, err)
		}
	}
}

func TestReturnURLAllowed(t *testing.T) {
	for _, c := range []struct {
		raw, prefix string
		ok          bool
	}{
		{"https://app.example.com/plugins", "https://app.example.com/", true},
		{"https://app.example.com/plugins?x=1", "https://app.example.com/plugins", true},
		{"https://app.example.com/plugins/a", "https://app.example.com/plugins", true},
		{"https://APP.example.com/", "https://app.example.com", true},
		{"https://app.example.com", "https://app.example.com", true},
		{"https://app.example.com.evil.net/", "https://app.example.com", false},
		{"https://app.example.com@evil.net/", "https://app.example.com", false},
		{"https://user@app.example.com/", "https://app.example.com/", false},
		{"https://app.example.com:8443/", "https://app.example.com/", false},
		{"http://app.example.com/", "https://app.example.com/", false},
		{"https://app.example.com/pluginsevil", "https://app.example.com/plugins", false},
		{"https://app.example.com/plugins/../admin", "https://app.example.com/plugins/", false},
		{"https://app.example.com/plugins/..", "https://app.example.com/plugins/", false},
		{"https://app.example.com/?a=1", "https://app.example.com/?a=1", true},
		{"https://app.example.com/?b=1", "https://app.example.com/?a=1", false},
		{"myapp:callback/x", "myapp:callback", true},
		{"myapp:other", "myapp:callback", false},
		{"myapp://host/cb", "myapp://host/", true},
		{"%zz", "https://app.example.com/", false},
	} {
		if got := returnURLAllowed(c.raw, c.prefix); got != c.ok {
			t.Errorf("returnURLAllowed(%q, %q) = %v, want %v", c.raw, c.prefix, got, c.ok)
		}
	}
}
