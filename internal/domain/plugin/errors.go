// Package plugin is berth's domain: plugins and their versions as the
// market lists them, the manifests that say what a version gives, the
// installs of a user or an organization, the permission of each tool call,
// and the approvals that "ask" calls wait for.
package plugin

import "github.com/luminyra/errs"

// The errors of the domain. Each has a stable BERTH_ code, which clients
// read as the reason of an error, and a message meant for end users.
var (
	ErrNotFound        = sentinel("BERTH_NOT_FOUND", "No such plugin, install or approval.")
	ErrNotAllowed      = sentinel("BERTH_NOT_ALLOWED", "This app does not offer that plugin.")
	ErrForbidden       = sentinel("BERTH_FORBIDDEN", "You may not do that.")
	ErrInvalid         = sentinel("BERTH_INVALID_ARGUMENT", "The request is invalid.")
	ErrConflict        = sentinel("BERTH_CONFLICT", "It changed since you read it. Read it again.")
	ErrNotApproved     = sentinel("BERTH_NOT_REVIEWED", "That version has not been approved for installs.")
	ErrIntegrity       = sentinel("BERTH_INTEGRITY", "The package does not match its integrity.")
	ErrManifest        = sentinel("BERTH_MANIFEST", "The plugin's manifest is not valid.")
	ErrNeedsApproval   = sentinel("BERTH_NEEDS_APPROVAL", "That tool needs approval before it runs.")
	ErrDenied          = sentinel("BERTH_DENIED", "That tool is not allowed.")
	ErrDecided         = sentinel("BERTH_ALREADY_DECIDED", "That approval was already decided.")
	ErrCredentials     = sentinel("BERTH_CREDENTIALS_REQUIRED", "The plugin needs a credential or a sign-in first.")
	ErrUnavailable     = sentinel("BERTH_UNAVAILABLE", "The plugin cannot be reached now. Try again.")
	ErrRateLimited     = sentinel("BERTH_RATE_LIMITED", "Too many calls. Try again in a moment.")
	ErrUnsupported     = sentinel("BERTH_UNSUPPORTED", "berth does not support that.")
	ErrAuthorization   = sentinel("BERTH_AUTHORIZATION", "The sign-in did not complete.")
	ErrConsent         = sentinel("BERTH_CONSENT_REQUIRED", "The plugin brings scripts. Agree to that first.")
	ErrDisabledInstall = sentinel("BERTH_DISABLED", "The plugin is switched off.")
)

// Field names the request field an error is about.
const Field errs.Key[string] = "field"

func sentinel(code, public string) error {
	return errs.Sentinel(code, errs.Code.Attr(code), errs.Public.Attr(public))
}

// Invalid returns an error matching ErrInvalid about field, with a message
// for the caller.
func Invalid(field, message string) error {
	return errs.Wrap(ErrInvalid, field+": "+message, errs.Public.Attr(field+": "+message), Field.Attr(field))
}

// BadManifest returns an error matching ErrManifest that says what is wrong.
func BadManifest(message string) error {
	return errs.Wrap(ErrManifest, message, errs.Public.Attr("The plugin's manifest is not valid: "+message))
}
