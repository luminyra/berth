package rpc

import (
	"testing"

	"github.com/luminyra/seal/pass"
)

func TestConsoleRolesAreScopedToWardApp(t *testing.T) {
	auth := Auth{Apps: []string{"control", "client"}, ConsoleRoles: map[string]ConsoleRoles{"control": {Admin: "manage", Operator: "review"}}}
	if _, err := auth.consoleUser(t.Context()); err == nil {
		t.Fatal("anonymous caller accepted")
	}
	id := pass.Identity{Subject: "user", App: "control", Roles: []string{"manage"}, OrgRoles: []string{"review"}}
	u, err := auth.consoleUser(pass.WithIdentity(t.Context(), id))
	if err != nil || !u.Admin || u.Operator {
		t.Fatalf("organization role elevated: %+v %v", u, err)
	}
	id.App = "client"
	id.Roles = []string{"manage", "review", ""}
	u, err = auth.consoleUser(pass.WithIdentity(t.Context(), id))
	if err != nil || u.Admin || u.Operator {
		t.Fatalf("unconfigured audience elevated: %+v %v", u, err)
	}
	id.App = "other"
	if _, err := auth.consoleUser(pass.WithIdentity(t.Context(), id)); err == nil {
		t.Fatal("unknown app accepted")
	}
	id.App = "control"
	id.Subject = "machine_0190a1b2-0000-7000-8000-0000000000a1"
	if _, err := auth.consoleUser(pass.WithIdentity(t.Context(), id)); err == nil {
		t.Fatal("machine accepted")
	}
}
