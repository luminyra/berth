package rpc

import (
	"context"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/luminyra/codec/json"
	"github.com/luminyra/trans"
)

// EnrollmentStore is shared by every replica. The deployment (not a request)
// chooses the per-app Ward, sandbox, webhook and plugin configurations.
type EnrollmentStore interface {
	Enrolled(ctx context.Context, issuer, app string) (bool, error)
	Enroll(ctx context.Context, issuer, app, controller, user string) (bool, error)
}

// Enrollments holds the immutable deployment plan and the PostgreSQL activation store.
type Enrollments struct {
	Issuer  string
	Pending map[string]bool
	Store   EnrollmentStore
}

var (
	errEnrollmentDenied      = ErrorDomain.Error(trans.PermissionDenied, "BERTH_ENROLLMENT_DENIED", "This account cannot enroll that app.")
	errEnrollmentConflict    = ErrorDomain.Error(trans.AlreadyExists, "BERTH_ALREADY_ENROLLED", "This app is already enrolled.")
	errEnrollmentUnavailable = ErrorDomain.Error(trans.Unavailable, "BERTH_ENROLLMENT_UNAVAILABLE", "The enrollment state is unavailable.")
	errEnrollmentRequest     = ErrorDomain.Error(trans.InvalidArgument, "BERTH_ENROLLMENT_INVALID", "Supply one target app_id.")
)

// requireApp is the common gate for the console, business RPCs, MCP and
// machine receipts. Existing static apps have no database dependency here.
func (a Auth) requireApp(ctx context.Context, app string) error {
	if !slices.Contains(a.Apps, app) {
		return errNoApp
	}
	active, err := a.enabled(ctx, app)
	if err != nil {
		return err
	}
	if !active {
		return errNoApp
	}
	return nil
}

func (a Auth) enabled(ctx context.Context, app string) (bool, error) {
	if !a.Enrollments.Pending[app] {
		return true, nil
	}
	e := a.Enrollments
	if e.Store == nil {
		return false, errEnrollmentUnavailable
	}
	ok, err := e.Store.Enrolled(ctx, e.Issuer, app)
	if err != nil {
		return false, errEnrollmentUnavailable
	}
	return ok, nil
}

type enrollmentView struct {
	AppID     string `json:"app_id"`
	Enabled   bool   `json:"enabled"`
	CanEnroll bool   `json:"can_enroll"`
}

func (a Auth) enrollment(w http.ResponseWriter, r *http.Request, u consoleUser) {
	if !u.CanEnroll {
		trans.WriteError(w, r, errEnrollmentDenied)
		return
	}
	var target string
	switch r.Method {
	case http.MethodGet:
		values := r.URL.Query()
		if len(values) != 1 || len(values["app_id"]) != 1 {
			trans.WriteError(w, r, errEnrollmentRequest)
			return
		}
		target = values.Get("app_id")
	case http.MethodPost:
		// No tenant settings, privileged roles, actor IDs or secrets are writable.
		// Decode strictly so extra fields cannot masquerade as applied policy.
		var in struct {
			AppID string `json:"app_id"`
		}
		if r.URL.RawQuery != "" {
			trans.WriteError(w, r, errEnrollmentRequest)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || (media != "application/json" && !strings.HasSuffix(media, "+json")) {
			http.Error(w, "expected JSON", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil {
			trans.WriteError(w, r, errEnrollmentRequest)
			return
		}
		if err := json.Unmarshal(body, &in); err != nil {
			trans.WriteError(w, r, errEnrollmentRequest)
			return
		}
		target = in.AppID
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if target == "" || target != strings.TrimSpace(target) {
		trans.WriteError(w, r, errEnrollmentRequest)
		return
	}
	if !slices.Contains(a.ConsoleRoles[u.App].EnrollmentTargets, target) || !slices.Contains(a.Apps, target) {
		trans.WriteError(w, r, errEnrollmentDenied)
		return
	}
	e := a.Enrollments
	if r.Method == http.MethodPost {
		if !e.Pending[target] {
			trans.WriteError(w, r, errEnrollmentConflict)
			return
		}
		if e.Store == nil {
			trans.WriteError(w, r, errEnrollmentUnavailable)
			return
		}
		ok, err := e.Store.Enroll(r.Context(), e.Issuer, target, u.App, u.User)
		if err != nil {
			trans.WriteError(w, r, errEnrollmentUnavailable)
			return
		}
		if !ok {
			trans.WriteError(w, r, errEnrollmentConflict)
			return
		}
		_ = trans.WriteJSON(w, http.StatusCreated, enrollmentView{AppID: target, Enabled: true})
		return
	}
	ok, err := a.enabled(r.Context(), target)
	if err != nil {
		trans.WriteError(w, r, err)
		return
	}
	_ = trans.WriteJSON(w, http.StatusOK, enrollmentView{AppID: target, Enabled: ok, CanEnroll: !ok})
}
