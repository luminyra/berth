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
	if typ, v, err := event.Decode([]byte(`{"type":"future.thing","data":{}}`)); err != nil || typ != "future.thing" || v != nil {
		t.Fatalf("unknown type: %v %v %v", typ, v, err)
	}
	if _, _, err := event.Decode([]byte(`{`)); err == nil {
		t.Fatal("bad JSON decoded")
	}
	if _, _, err := event.Decode([]byte(`{"type":"install.removed","data":[]}`)); err == nil {
		t.Fatal("bad data decoded")
	}
	if _, _, err := event.Decode([]byte(`{"type":"approval.decided","data":[]}`)); err == nil {
		t.Fatal("bad data decoded")
	}
}
