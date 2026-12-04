package adminstate

import "errors"

// The refusals of a site admin's change to a user's access, as the JSON
// API answers them (409, with the code) and the admin console names them.
const (
	// RefusedSelf: an admin disabling, or removing the admin access of,
	// their own account.
	RefusedSelf = "self_protected"
	// RefusedLastAdmin: the change would leave no admin who can sign in.
	RefusedLastAdmin = "last_admin"
	// RefusedAdminFromConfig: removing the admin access of an account
	// GITSTACK_ADMIN_ACCOUNTS lists, which its next sign-in would give back.
	RefusedAdminFromConfig = "admin_from_config"
)

// UserRefusal is a change to a user that a guard refused; nothing changed.
type UserRefusal struct {
	Code    string
	Message string
}

func (e *UserRefusal) Error() string { return e.Message }

// ErrSignOutIncomplete reports a write that stuck while some of the user's
// sessions or gs devices could not be signed out (they may come back after
// a restart). Retrying signs out what is left.
var ErrSignOutIncomplete = errors.New("some sessions or devices could not be signed out")
