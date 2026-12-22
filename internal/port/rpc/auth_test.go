package rpc

import (
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
	"github.com/luminyra/trans"
	"github.com/luminyra/writ"
)

// The client reads the public message of an error, or the standard text of
// its code, and never the error's own text, which may name tables and
// addresses.
func TestToPublicHidesInternalText(t *testing.T) {
	const secret = `UPDATE installs: dial tcp 10.0.0.5:5432: password authentication failed for user "berth"`
	for name, tc := range map[string]struct {
		err     error
		code    trans.Code
		reason  string
		message string
	}{
		"a revision conflict without a public message": {errs.Wrap(writ.Conflict("install", "i1", 3), secret), trans.Aborted, "WRIT_CONFLICT", ""},
		"an aggregate not found":                       {errs.Wrap(writ.ErrNotFound, secret), trans.NotFound, "WRIT_NOT_FOUND", ""},
		"an empty public message":                      {errs.New(secret, errs.Code.Attr("BERTH_UNAVAILABLE"), errs.Public.Attr("")), trans.Unavailable, "BERTH_UNAVAILABLE", ""},
		"a cause under a public message":               {errs.Wrap(plugin.ErrUnavailable, secret), trans.Unavailable, "BERTH_UNAVAILABLE", "The plugin cannot be reached now. Try again."},
		"an error without a code":                      {errors.New(secret), trans.Internal, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := trans.Public(toPublic(tc.err))
			if p.Code != tc.code || p.Reason != tc.reason {
				t.Errorf("answered %v %q, want %v %q", p.Code, p.Reason, tc.code, tc.reason)
			}
			if tc.message != "" && p.Message != tc.message {
				t.Errorf("message %q, want %q", p.Message, tc.message)
			}
			if p.Message == "" || strings.Contains(p.Message, "installs") || strings.Contains(p.Message, "10.0.0.5") || strings.Contains(p.Message, "i1") {
				t.Errorf("the client reads %q", p.Message)
			}
		})
	}
}
