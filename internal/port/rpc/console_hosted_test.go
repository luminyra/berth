package rpc

import (
	"context"
	"testing"
)

func TestHostedConsoleCallbacksStayNarrow(t *testing.T) {
	statusCalls, reapCalls := 0, 0
	auth := Auth{Hosted: &HostedConsole{
		Status: func(context.Context) (any, error) { statusCalls++; return map[string]any{"mode": "process"}, nil },
		Reap:   func(context.Context) (any, error) { reapCalls++; return map[string]any{"local_cells": 1}, nil },
	}}
	if auth.Hosted == nil || auth.Hosted.Status == nil || auth.Hosted.Reap == nil {
		t.Fatal("hosted callbacks are not configured")
	}
	if _, err := auth.Hosted.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Hosted.Reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	if statusCalls != 1 || reapCalls != 1 {
		t.Fatalf("callback calls = %d/%d", statusCalls, reapCalls)
	}
}
