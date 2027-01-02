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

func TestOperatorsOfTheConsoleAppManageTheAppTheyServe(t *testing.T) {
	auth := Auth{Apps: []string{"client"}, Consoles: map[string]string{"deck": "client"},
		ConsoleRoles: map[string]ConsoleRoles{"client": {Admin: "manage", EnrollmentRole: "enroll", EnrollmentTargets: []string{"other"}}}}
	id := pass.Identity{Subject: "user", App: "deck", Roles: []string{"manage", "enroll"}, OrgRoles: []string{"owner"}}
	u, err := auth.consoleUser(pass.WithIdentity(t.Context(), id))
	if err != nil || u.App != "client" || u.ConsoleApp != "deck" || !u.Admin || u.Operator || u.CanEnroll || len(u.OrgRoles) != 0 {
		t.Fatalf("operator: %+v %v", u, err)
	}
	id.Roles, id.OrgRoles = []string{"viewer"}, []string{"manage"}
	if u, err = auth.consoleUser(pass.WithIdentity(t.Context(), id)); err != nil || u.Admin {
		t.Fatalf("operator without the role elevated: %+v %v", u, err)
	}
	// An operator is no user of the app, and no caller of anything else.
	if _, err := auth.Caller(pass.WithIdentity(t.Context(), id)); err == nil {
		t.Fatal("operator accepted as a user of an app")
	}
}
