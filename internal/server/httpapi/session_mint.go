package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The sign_in_method values: how the person proved who they are, on the
// login, signup and reauth analytics events (docs/design/2026-11-01-sign-in.md,
// "Sessions, re-authentication, and what revokes what").
const (
	signInGitHub   = "github"
	signInDev      = "dev"
	signInRecovery = "recovery"
)

// errAccountDisabled refuses a session to a disabled account.
var errAccountDisabled = errors.New("account disabled")

// sessionMint is one session to mint: who, how they proved it, and the
// analytics event that records it.
type sessionMint struct {
	User *users.User
	// Method is the sign_in_method: signInGitHub, signInPasskey,
	// signInOIDC, signInDev or signInRecovery; a re-authentication passes
	// its proof's method name, one of the same.
	Method string
	// Event is the analytics event ("login", "signup", "reauth"); "" sends
	// none.
	Event string
	// Props are the event's properties beyond handle and sign_in_method.
	Props map[string]any
	// Restricted is the session's restriction: "" for an ordinary
	// session, sessions.RestrictedRecovery or RestrictedRecoveryAdmin for
	// a recovery link's, which lasts sessions.RecoveryTTL.
	Restricted string
}

// mintSession is every sign-in's last step, whatever the method: the
// GitHub callback and signup, dev login, re-authentication, a recovery
// link and the recovery's completion. It refuses a
// disabled account (errAccountDisabled), promotes a bootstrap admin
// (GITSTACK_ADMIN_ACCOUNTS), mints a fresh session id with authed_at now
// (never the browser's existing id: no session fixation), revokes the
// session the browser's cookie named, sets the cookie, and sends the
// analytics event. It returns the user as signed in, promotion included.
func (s *Server) mintSession(w http.ResponseWriter, r *http.Request, m sessionMint) (*users.User, error) {
	u, _, err := s.mintSessionID(w, r, m)
	return u, err
}

// mintSessionID is mintSession that also returns the new session's id.
func (s *Server) mintSessionID(w http.ResponseWriter, r *http.Request, m sessionMint) (*users.User, string, error) {
	u := m.User
	if u.Disabled {
		return nil, "", errAccountDisabled
	}
	u = s.promoteAdmin(r, u)

	sid, err := randomState()
	if err != nil {
		return nil, "", err
	}
	csrfTok, err := randomState()
	if err != nil {
		return nil, "", err
	}
	// The browser's previous session, whoever it was for, ends here. A
	// failed delete is logged rather than refusing the sign-in: the old
	// session is evicted from memory either way, and only a restart before
	// the sweep could bring its row back.
	if c, err := r.Cookie(sessions.CookieName); err == nil && c.Value != "" {
		if err := s.sessions.Delete(r.Context(), c.Value); err != nil {
			log.ErrorContext(r.Context(), "sign-in: revoke the previous session", "err", err)
		}
	}
	now := time.Now()
	ttl := sessions.TTL
	if m.Restricted != "" {
		ttl = sessions.RecoveryTTL
	}
	s.sessions.Put(r.Context(), sid, sessions.Session{
		UserULID:   u.ULID,
		CSRFToken:  csrfTok,
		ExpiresAt:  now.Add(ttl),
		AuthedAt:   now,
		Restricted: m.Restricted,
	})
	setSessionCookie(w, r, sid, int(ttl.Seconds()))

	if m.Event != "" {
		props := map[string]any{"handle": u.Handle, "sign_in_method": m.Method}
		for k, v := range m.Props {
			props[k] = v
		}
		s.analytics.Capture(u.ULID, m.Event, props)
	}
	return u, sid, nil
}

// promoteAdmin runs the bootstrap-admin promotion and returns the user as
// it now stands. A failed promotion does not fail the sign-in: the user
// signs in, and the startup sweep retries on the next boot.
func (s *Server) promoteAdmin(r *http.Request, u *users.User) *users.User {
	next, err := users.EnsureAdmin(r.Context(), s.users, u, s.adminAccounts())
	if err != nil {
		log.ErrorContext(r.Context(), "bootstrap admin promotion failed", "handle", u.Handle, "err", err)
		return u
	}
	if next.IsAdmin && !u.IsAdmin {
		log.InfoContext(r.Context(), "bootstrap admin promoted", "handle", next.Handle)
	}
	return next
}
