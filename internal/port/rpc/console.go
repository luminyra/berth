package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/luminyra/seal"
	"github.com/luminyra/trans"
	ward "github.com/luminyra/ward/sdk/go"
)

// ConsoleRoles is configured separately for each trusted Ward audience.
// Empty role names disable the corresponding delegation.
type ConsoleRoles struct {
	Admin, Operator, EnrollmentRole string
	EnrollmentTargets               []string
}

type consoleUser struct {
	App       string   `json:"appId"`
	User      string   `json:"userId"`
	Org       string   `json:"organizationId"`
	OrgRoles  []string `json:"organizationRoles"`
	Admin     bool     `json:"admin"`
	Operator  bool     `json:"operator"`
	CanEnroll bool     `json:"canEnroll,omitempty"`
	// ConsoleApp is the app of an operator who is no user of App.
	ConsoleApp string `json:"consoleApp,omitempty"`
}

func (a Auth) consoleUser(ctx context.Context) (consoleUser, error) {
	id, ok := ward.UserFromContext(ctx)
	if !ok {
		return consoleUser{}, errNotUser
	}
	if app := a.Consoles[id.AppID]; app != "" {
		if err := a.requireApp(ctx, app); err != nil {
			return consoleUser{}, err
		}
		roles := a.ConsoleRoles[app]
		return consoleUser{App: app, User: id.UserID, OrgRoles: []string{}, ConsoleApp: id.AppID,
			Admin:    roles.Admin != "" && id.HasRole(roles.Admin),
			Operator: roles.Operator != "" && id.HasRole(roles.Operator)}, nil
	}
	if err := a.requireApp(ctx, id.AppID); err != nil {
		return consoleUser{}, err
	}
	roles := a.ConsoleRoles[id.AppID]
	return consoleUser{App: id.AppID, User: id.UserID, Org: id.OrganizationID, OrgRoles: append([]string{}, id.OrganizationRoles...),
		CanEnroll: roles.EnrollmentRole != "" && len(roles.EnrollmentTargets) > 0 && id.HasRole(roles.EnrollmentRole),
		Admin:     roles.Admin != "" && id.HasRole(roles.Admin),
		Operator:  roles.Operator != "" && id.HasRole(roles.Operator)}, nil
}

// Console delegates only interactive operations. The gateway still decodes
// the original protobuf requests and runs the same RPC scope checks.
// Neither API keys nor a client-supplied header, a gateway's signed one
// included, can create this context.
func (a Auth) Console(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := strings.CutPrefix(r.URL.Path, "/v1/console/")
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ctx, err := a.ConsoleVerifier.AuthenticateRequest(r)
		if err != nil {
			trans.WriteError(w, r, ErrorDomain.Error(trans.Unauthenticated, "BERTH_INVALID_SESSION", "Invalid Ward session."))
			return
		}
		u, err := a.consoleUser(ctx) //nolint:contextcheck // Ward derives the verified identity from r.Context().
		if err != nil {
			trans.WriteError(w, r, err)
			return
		}
		if route == "enrollments" {
			a.enrollment(w, r, u)
			return
		}
		if route == "me" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(u)
			return
		}
		if route == "hosted" || route == "hosted:reap" {
			if !u.Operator {
				trans.WriteError(w, r, errNoOperator)
				return
			}
			if a.Hosted == nil {
				http.NotFound(w, r)
				return
			}
			var value any
			switch route {
			case "hosted":
				if r.Method != http.MethodGet {
					w.Header().Set("Allow", http.MethodGet)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				value, err = a.Hosted.Status(ctx)
			case "hosted:reap":
				if r.Method != http.MethodPost {
					w.Header().Set("Allow", http.MethodPost)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				var body struct{}
				if decodeErr := (trans.JSONBody{MaxBytes: 1024, DisallowUnknownFields: true}).Decode(r.Body, &body); decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
					trans.WriteError(w, r, ErrorDomain.Error(trans.InvalidArgument, "BERTH_INVALID_ARGUMENT", "Invalid hosted runner request."))
					return
				}
				value, err = a.Hosted.Reap(ctx)
			}
			if err != nil {
				trans.WriteError(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(value)
			return
		}
		k := Key{Name: "ward:" + u.User, ConsoleUser: u.User}
		scope := OperatorScope
		switch {
		case matches(route, "app/plugins", "app/plugins/*", "app/approvals", "app/approvals/*:decide", "app/audit",
			"app/submissions", "app/submissions/*/versions/*", "app/submissions/*/versions/*/file", "app/official",
			"app/publishers", "app/publishers/*", "app/content/*:suspend", "app/reports", "app/reports/*:resolve", "app/market"):
			if !u.Admin {
				trans.WriteError(w, r, errNotAdmin)
				return
			}
			k.App = u.App
			scope = AdminScope
		case matches(route, "sources", "sources/*", "plugins", "plugins:import", "plugins:addRemote", "plugins/*/versions", "plugins/*/versions/*:review"):
			if !u.Operator {
				trans.WriteError(w, r, errNoOperator)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		ctx = seal.WithClaims(ctx, &seal.Claims{Subject: k.Name, Tenant: k.App, Scopes: []string{scope}})
		req := r.Clone(context.WithValue(ctx, keyKey{}, k)) //nolint:contextcheck // Preserve Ward's verified request context.
		req.URL.Path = "/v1/admin/" + route
		req.URL.RawPath = ""
		next.ServeHTTP(w, req)
	})
}

func matches(route string, patterns ...string) bool {
	for _, pattern := range patterns {
		if ok, _ := path.Match(pattern, route); ok {
			return true
		}
	}
	return false
}
