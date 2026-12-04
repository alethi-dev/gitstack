// Package signup decides who may create an account: the operator's signup
// mode and allowlist, the user cap, invites, and the account-creation
// throttle. Every sign-in method asks it the same way, so the rules live in
// one place rather than inside each method's callback.
package signup

import (
	"errors"
	"strings"
)

// ErrSignupClosed is returned by Gate.Decide when the mode is "closed" and
// the caller is not yet a registered user.
var ErrSignupClosed = errors.New("signup closed")

// ErrNotAllowed is returned by Gate.Decide when the mode is "allowlist" and
// the caller's GitHub login is not on it.
var ErrNotAllowed = errors.New("not on allowlist")

// ErrServerFull is returned by Gate.Decide when the mode would admit the new
// user but the server has reached its configured user cap
// (GITSTACK_SIGNUP_USER_CAP, #249). Distinct from ErrSignupClosed so the
// login page can pitch the waitlist as "at capacity" rather than "not
// accepting signups".
var ErrServerFull = errors.New("server at user cap")

// Method is how a new account signs in.
type Method string

const (
	// MethodGitHub is GitHub sign-in.
	MethodGitHub Method = "github"
	// MethodPasskey is a passkey made at signup.
	MethodPasskey Method = "passkey"
	// MethodOIDC is the server's OIDC provider.
	MethodOIDC Method = "oidc"
)

// Request describes the signup being decided.
type Request struct {
	Method Method
	// GitHubLogin is the GitHub login, which the allowlist matches. "" for
	// a method with no GitHub account, or before GitHub has answered.
	GitHubLogin string
}

// Gate decides whether a new account is allowed.
type Gate struct {
	Mode      string   // "" | "open" | "allowlist" | "closed". "" is treated as "open".
	Allowlist []string // GitHub logins; compared lowercased.

	// Full reports the server has reached its configured user cap (#249),
	// computed per request from a cached user count; always false when no
	// cap is configured. A full server refuses signups the mode would
	// otherwise admit, open and allowlist alike: the cap bounds total
	// accounts, and the operator's past-the-cap admission path is an
	// invite (a valid claim overrides the gate in Admission.Admit, exactly
	// as it does for closed mode). Mode refusals win over the cap so a
	// closed or allowlist-miss refusal keeps its specific message.
	Full bool
}

// OpenMode reports whether the mode admits any new user: "open", or ""
// which Decide treats as open. The account-creation throttle (#201)
// applies only in this posture; closed and allowlist admissions are
// operator-bounded already.
func (g Gate) OpenMode() bool {
	return g.Mode == "" || g.Mode == "open"
}

// OpenTo reports whether anyone could sign up right now, by any method,
// without an invite: open mode and below the cap.
func (g Gate) OpenTo() bool {
	return g.OpenMode() && g.Decide(Request{}) == nil
}

// Decide returns nil if req is allowed, ErrSignupClosed when signup is
// closed to new users, ErrNotAllowed when the allowlist rejects, or
// ErrServerFull when the
// mode would admit but the user cap is reached.
func (g Gate) Decide(req Request) error {
	switch g.Mode {
	case "", "open":
		return g.capacity()
	case "closed":
		return ErrSignupClosed
	case "allowlist":
		target := strings.ToLower(req.GitHubLogin)
		if target == "" {
			return ErrNotAllowed
		}
		for _, l := range g.Allowlist {
			if strings.ToLower(l) == target {
				return g.capacity()
			}
		}
		return ErrNotAllowed
	default:
		return ErrSignupClosed
	}
}

// capacity is the cap check applied to a mode-admitted new user: nil below
// the cap (or with no cap configured), ErrServerFull at it.
func (g Gate) capacity() error {
	if g.Full {
		return ErrServerFull
	}
	return nil
}
