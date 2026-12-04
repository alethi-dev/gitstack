// Package methods is what the sign-in methods have in common
// (docs/design/2026-11-01-sign-in.md, "Methods are generic"): each method
// says whether this server can use it and whether an account has it, and
// re-authenticates the person signed in. The re-authentication page loops
// over the account's methods, and the server checks every method's result
// the same way: it must be the session's own user (ErrWrongAccount).
//
// Passkeys (when the public URL can have a relying party), GitHub and the
// OIDC provider (when GITSTACK_OIDC_* configure one) are the methods; dev
// login is one when GITSTACK_DEV_AUTH is on, so the sandbox and e2e can
// re-authenticate. The settings page lists an account's identities and
// lets one go only while another works here (Set.Works, users.CanRemove).
package methods

import (
	"context"
	"errors"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The methods' names: an identity's method, and the analytics events'
// sign_in_method.
const (
	GitHub = users.MethodGitHub
	// Dev is dev login (GITSTACK_DEV_AUTH). Its accounts carry no identity.
	Dev = "dev"
)

// ErrWrongAccount refuses a re-authentication that proved some other
// account (or none) than the session's: signing in to GitHub as someone
// else must not count. Its code is reauth_wrong_account.
var ErrWrongAccount = errors.New("methods: re-authentication proved another account")

// Method is one way to sign in.
type Method interface {
	// Name is the method's name: Passkey, GitHub, OIDC, Dev.
	Name() string
	// Label names the method on its button ("GitHub").
	Label() string
	// Usable reports whether this server is set up for it.
	Usable() bool
	// Has reports whether u signs in with it.
	Has(ctx context.Context, u *users.User) (bool, error)
	// Works reports whether id, an identity of this method, signs in on
	// this server (a passkey made for another host does not).
	Works(id users.Identity) bool
	// BeginReauth starts proving that the person at the browser is
	// in.User. It either sends the browser on (Step.Redirect: a provider
	// round trip whose callback finishes it) or finishes at once
	// (Step.Proof). The form values of the re-authentication page's
	// POST are in r.
	BeginReauth(w http.ResponseWriter, r *http.Request, in Reauth) (Step, error)
}

// Reauth is a re-authentication to begin.
type Reauth struct {
	// User is the session's user, the one to prove.
	User *users.User
	// Next is where the browser goes once it is done, already checked by
	// nextpath.Safe.
	Next string
}

// Step is what BeginReauth did: one of Redirect and Proof is set.
type Step struct {
	// Redirect is the URL the browser goes to next.
	Redirect string
	// Proof is a re-authentication the method finished at once.
	Proof *Proof
}

// Proof is a finished re-authentication: the account the method proved.
type Proof struct {
	// Method is the method's name.
	Method string
	// UserULID is the account the person proved they hold; "" when the
	// credential signs in no account.
	UserULID string
}

// Check holds the proof to the session's user, sessionULID: anything else
// is ErrWrongAccount.
func (p Proof) Check(sessionULID string) error {
	if p.UserULID == "" || sessionULID == "" || p.UserULID != sessionULID {
		return ErrWrongAccount
	}
	return nil
}

// Set is the methods this server offers, in the order the pages list them.
type Set struct {
	methods []Method
}

// NewSet keeps the usable ones of ms, in order. A nil method is skipped.
func NewSet(ms ...Method) Set {
	var s Set
	for _, m := range ms {
		if m != nil && m.Usable() {
			s.methods = append(s.methods, m)
		}
	}
	return s
}

// Get is the usable method named name.
func (s Set) Get(name string) (Method, bool) {
	for _, m := range s.methods {
		if m.Name() == name {
			return m, true
		}
	}
	return nil, false
}

// Works reports whether id signs in on this server: one of the set's
// methods is id's and says it works. It is the last-method guard's
// users.Works.
func (s Set) Works(id users.Identity) bool {
	m, ok := s.Get(id.Method)
	return ok && m.Works(id)
}

// For is the methods u can re-authenticate with here, in order.
func (s Set) For(ctx context.Context, u *users.User) ([]Method, error) {
	var out []Method
	for _, m := range s.methods {
		has, err := m.Has(ctx, u)
		if err != nil {
			return nil, err
		}
		if has {
			out = append(out, m)
		}
	}
	return out, nil
}
