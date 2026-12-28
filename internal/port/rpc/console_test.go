package rpc

import (
	"testing"

	ward "github.com/luminyra/ward/sdk"
)

func TestConsoleRolesAreScopedToWardApp(t *testing.T) {
	auth := Auth{Apps: []string{"control", "client"}, ConsoleRoles: map[string]ConsoleRoles{"control": {Admin: "manage", Operator: "review"}}}
	id := ward.Identity{UserID: "user", AppID: "control", Roles: []string{"manage"}, OrganizationRoles: []string{"review"}}
	u, err := auth.consoleUser(t.Context(), id)
	if err != nil || !u.Admin || u.Operator {
		t.Fatalf("organization role elevated: %+v %v", u, err)
	}
	id.AppID = "client"
	id.Roles = []string{"manage", "review", ""}
	u, err = auth.consoleUser(t.Context(), id)
	if err != nil || u.Admin || u.Operator {
		t.Fatalf("unconfigured audience elevated: %+v %v", u, err)
	}
	id.AppID = "other"
	if _, err := auth.consoleUser(t.Context(), id); err == nil {
		t.Fatal("unknown app accepted")
	}
	id.AppID = "control"
	id.UserID = "machine_0190a1b2-0000-7000-8000-0000000000a1"
	if _, err := auth.consoleUser(t.Context(), id); err == nil {
		t.Fatal("machine accepted")
	}
}
