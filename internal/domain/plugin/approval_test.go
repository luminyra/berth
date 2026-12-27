package plugin

import (
	"testing"
	"time"
)

func TestApprovalRunningPastDeadline(t *testing.T) {
	t.Parallel()
	now := time.Now()
	a := NewApproval("a1", Approval{}, nil, now, time.Minute)
	if err := a.Begin(true, "owner", "", now.Add(59*time.Second)); err != nil {
		t.Fatal(err)
	}
	later := now.Add(61 * time.Second)
	if !a.Live(later, 0) {
		t.Fatal("a claimed call was eligible for a second run")
	}
	if err := a.Abandon(nil, later); err != nil {
		t.Fatal(err)
	}
	if a.Live(later, 0) {
		t.Fatal("the abandoned call remained in progress")
	}
}

func TestCancelApproval(t *testing.T) {
	t.Parallel()
	now := time.Now()
	open := func() *Approval {
		return NewApproval("a1", Approval{Caller: "machine"}, nil, now, time.Minute)
	}
	a := open()
	if err := a.Cancel(now); err != nil || a.State != ApprovalCancelled || a.DecidedBy != a.Caller || a.Live(now, time.Hour) {
		t.Fatalf("withdrawal: %+v, %v", a, err)
	}
	if a.Begin(true, "owner", "", now) != ErrDecided || a.State != ApprovalCancelled {
		t.Fatal("late approval claimed a withdrawn call")
	}
	a = open()
	if a.Cancel(a.ExpiresAt) != ErrDecided || a.State != ApprovalExpired {
		t.Fatal("withdrawal overwrote expiry")
	}
	a = open()
	if err := a.Begin(true, "owner", "", now); err != nil {
		t.Fatal(err)
	}
	if a.Cancel(now) != ErrDecided || a.State != ApprovalRunning || a.DecidedBy != "owner" {
		t.Fatal("withdrawal overwrote a claimed call")
	}
}
