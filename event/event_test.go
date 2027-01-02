package event_test

import (
	"testing"

	"github.com/luminyra/berth/event"
)

func TestDecode(t *testing.T) {
	typ, v, err := event.Decode([]byte(`{"type":"approval.requested","data":{"name":"approval.requested","aggregate":"a1","app_id":"app","plugin_id":"demo","tool":"wipe","arguments":{"folder":"/x"},"caller_id":"machine_1","owner_id":"u1","expires_at":"2026-01-01T00:00:00Z"}}`))
	a, ok := v.(event.Approval)
	if err != nil || typ != event.ApprovalRequested || !ok || a.ApprovalID() != "a1" || a.Tool != "wipe" || a.ExpiresAt.IsZero() {
		t.Fatalf("%v %+v %v", typ, v, err)
	}
	typ, v, err = event.Decode([]byte(`{"type":"install.created","data":{"aggregate":"i1","app_id":"app","scope":"user","owner_id":"u1","plugin_id":"calc","version":"0.1.0","actor_id":"u1"}}`))
	if i, ok := v.(event.Install); err != nil || typ != event.InstallCreated || !ok || i.InstallID() != "i1" || i.Scope != "user" {
		t.Fatalf("%v %+v %v", typ, v, err)
	}
	typ, v, err = event.Decode([]byte(`{"type":"submission.reviewed","data":{"name":"Minutes","aggregate":"c-1","version":"1.0.0","at":"2027-01-01T00:00:00Z","app_id":"app","plugin_id":"c-1","review":"rejected","note":"Says too little.","user_id":"u1"}}`))
	if s, ok := v.(event.Submission); err != nil || typ != event.SubmissionReviewed || !ok || s.PluginID != "c-1" || s.Name != "Minutes" || s.Version != "1.0.0" ||
		s.Review != "rejected" || s.Note == "" || s.UserID != "u1" || s.At.IsZero() {
		t.Fatalf("%v %+v %v", typ, v, err)
	}
	typ, v, err = event.Decode([]byte(`{"type":"plugin.suspended","data":{"name":"Minutes","version":1,"app_id":"app","plugin_id":"c-1","suspended":true,"reason":"Spam","user_id":"u1"}}`))
	if s, ok := v.(event.Suspension); err != nil || typ != event.PluginSuspended || !ok || !s.Suspended || s.Name != "Minutes" || s.Reason != "Spam" {
		t.Fatalf("%v %+v %v", typ, v, err)
	}
	if typ, v, err := event.Decode([]byte(`{"type":"future.thing","data":{}}`)); err != nil || typ != "future.thing" || v != nil {
		t.Fatalf("unknown type: %v %v %v", typ, v, err)
	}
	if _, _, err := event.Decode([]byte(`{`)); err == nil {
		t.Fatal("bad JSON decoded")
	}
	for _, typ := range []event.Type{event.InstallRemoved, event.ApprovalDecided, event.SubmissionReviewed, event.PluginSuspended} {
		if _, _, err := event.Decode([]byte(`{"type":"` + string(typ) + `","data":[]}`)); err == nil {
			t.Fatalf("bad data of %s decoded", typ)
		}
	}
}
