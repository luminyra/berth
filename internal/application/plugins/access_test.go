package plugins

import (
	"testing"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
)

// An app's own plugin is offered by that app without a decision, and by no
// other app, whatever that one decided.
func TestOwnPluginsAreOfferedByTheirAppAlone(t *testing.T) {
	yes, no := plugin.AppPlugin{Allowed: true}, plugin.AppPlugin{}
	for _, tc := range []struct {
		name    string
		open    bool
		owner   string
		app     plugin.AppPlugin
		decided bool
		want    bool
	}{
		{"platform, closed", false, "", no, false, false},
		{"platform, open", true, "", no, false, true},
		{"platform, allowed", false, "", yes, true, true},
		{"platform, forbidden", true, "", no, true, false},
		{"own, closed", false, "app", no, false, true},
		{"own, forbidden", true, "app", no, true, false},
		{"other's, open", true, "other", no, false, false},
		{"other's, allowed", true, "other", yes, true, false},
	} {
		if got := (AppPolicy{Open: tc.open}).allows("app", tc.owner, tc.app, tc.decided); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestAbove(t *testing.T) {
	versions := []plugin.Version{{Version: "1.9.0"}, {Version: "1.10.0", Review: plugin.Withdrawn}, {Version: "1.2.0"}}
	for v, ok := range map[string]bool{"1.10.1": true, "2.0.0": true, "1.10.0": false, "1.10.0-rc.1": false, "1.9.1": false, "": true} {
		if err := above(v, versions); (err == nil) != ok {
			t.Errorf("%q: %v", v, err)
		}
	}
	if err := above("0.0.1", nil); err != nil {
		t.Error(err)
	}
}

func TestCommunityIDs(t *testing.T) {
	a, b := communityID(), communityID()
	if a == b || len(a) != 22 || a[:2] != "c-" || !plugin.ValidID(a) {
		t.Errorf("%q %q", a, b)
	}
}

// Only people publish and report, before anything is read.
func TestMachinesDoNotPublish(t *testing.T) {
	s, err := New(Options{Store: panicStore{t: t}, Blobs: noopBlobs{}, Sealer: noopSealer{}, Runtime: noopRuntime{}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, c := t.Context(), Caller{App: "app", User: "u1", Agent: "machine_1"}
	for name, run := range map[string]func() error{
		"Publisher":       func() error { _, err := s.Publisher(ctx, c); return err },
		"MySubmissions":   func() error { _, err := s.MySubmissions(ctx, c); return err },
		"CheckSubmission": func() error { _, err := s.CheckSubmission(ctx, c, Submission{}); return err },
		"Submit": func() error {
			_, err := s.Submit(ctx, SubmitRequest{Caller: c, Submission: Submission{Name: "a", Summary: "b", Version: "1.0.0"}})
			return err
		},
		"Report": func() error { return s.Report(ctx, ReportRequest{Caller: c, PluginID: "p", Reason: "other"}) },
	} {
		if code := errorCode(run()); code != "BERTH_FORBIDDEN" {
			t.Errorf("%s: %q", name, code)
		}
	}
	// And only machines read contents.
	if _, err := s.Contents(ctx, Caller{App: "app", User: "u1"}); errorCode(err) != "BERTH_FORBIDDEN" {
		t.Error("a user read contents")
	}
}

func errorCode(err error) string {
	code, _ := errs.Code.Outer(err)
	return code
}
