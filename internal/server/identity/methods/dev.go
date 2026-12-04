package methods

import (
	"context"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// DevMethod is dev login (GITSTACK_DEV_AUTH), a method only so the sandbox
// and e2e can re-authenticate. The person types a handle, as on the login
// page, and the handle is the proof. Register it only when dev auth is on:
// anyone can sign in as anyone with it.
type DevMethod struct {
	Users users.Store
}

// Name is Dev.
func (DevMethod) Name() string { return Dev }

// Label is "Local dev".
func (DevMethod) Label() string { return "Local dev" }

// Usable is always true: the server registers it only with dev auth on.
func (d DevMethod) Usable() bool { return d.Users != nil }

// Has is true for every account: dev login signs in any handle.
func (DevMethod) Has(context.Context, *users.User) (bool, error) { return true, nil }

// Works is false: dev login has no identities, so it never keeps another
// method removable.
func (DevMethod) Works(users.Identity) bool { return false }

// BeginReauth finishes at once with the account the form's handle names.
// Unlike dev login it never creates one: an unknown handle proves no
// account.
func (d DevMethod) BeginReauth(_ http.ResponseWriter, r *http.Request, _ Reauth) (Step, error) {
	p := &Proof{Method: Dev}
	handle := strings.ToLower(strings.TrimSpace(r.PostFormValue("handle")))
	if users.ValidHandle(handle) {
		if u, ok := d.Users.ByHandle(r.Context(), handle); ok {
			p.UserULID = u.ULID
		}
	}
	return Step{Proof: p}, nil
}
