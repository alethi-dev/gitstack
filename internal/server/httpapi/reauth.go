package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
)

// Re-authentication (docs/design/2026-11-01-sign-in.md, "Sessions,
// re-authentication, and what revokes what"): an action that needs a recent
// sign-in (sessions.RecentAuth) sends the browser to the re-authentication
// page (ui/server, /login/reauth), which lists the account's own methods.
// Each is a form that POSTs to /auth/reauth with the session's CSRF token;
// the method either sends the browser to its provider, whose callback
// finishes the re-authentication, or finishes at once. Either way
// finishReauth holds the result to the session's own user and rotates the
// session, with authed_at now.

// reauthPath is the re-authentication page; reauthPageURL builds its URL.
const reauthPath = "/login/reauth"

// reauthPageURL is the re-authentication page returning to next, showing
// the refusal code errCode ("" for none).
func reauthPageURL(next, errCode string) string {
	q := url.Values{}
	q.Set("next", nextpath.Safe(next))
	if errCode != "" {
		q.Set("err", errCode)
	}
	return reauthPath + "?" + q.Encode()
}

// signInMethods is the methods this server offers: passkeys when the
// public URL can have them, GitHub when its OAuth app is configured, the
// OIDC provider when GITSTACK_OIDC_* name one, dev login when dev auth is
// on.
func (s *Server) signInMethods() methods.Set {
	gh := methods.GitHubMethod{Users: s.users}
	if s.oauthClient() != nil && s.ghStates != nil {
		gh.Start = s.startGitHubOAuth
	}
	var dev methods.Method
	if s.devAuth {
		dev = methods.DevMethod{Users: s.users}
	}
	return methods.NewSet(s.passkeyMethod(), gh, s.oidcMethod(), dev)
}

// SignInMethods is the methods this server offers, for the settings page's
// Sign-in methods section.
func (s *Server) SignInMethods() methods.Set { return s.signInMethods() }

// ReauthMethods is the methods u can re-authenticate with on this server,
// for the re-authentication page.
func (s *Server) ReauthMethods(ctx context.Context, u *users.User) ([]methods.Method, error) {
	return s.signInMethods().For(ctx, u)
}

// cookieSession resolves the browser's session cookie itself, for the auth
// routes the auth middleware skips (the GitHub callback): its id, the
// session and its user. A disabled user has none.
func (s *Server) cookieSession(r *http.Request) (string, sessions.Session, *users.User, bool) {
	c, err := r.Cookie(sessions.CookieName)
	if err != nil || c.Value == "" {
		return "", sessions.Session{}, nil, false
	}
	sess, ok := s.sessions.Get(r.Context(), c.Value)
	if !ok {
		return "", sessions.Session{}, nil, false
	}
	u, ok := s.users.ByULID(r.Context(), sess.UserULID)
	if !ok || u.Disabled {
		return "", sessions.Session{}, nil, false
	}
	return c.Value, sess, u, true
}

// handleReauth serves POST /auth/reauth: start re-authenticating the
// session's user with the form's method, back to the form's next. The form
// carries the session's CSRF token as a field, since a provider round trip
// must leave through a plain form POST; the CSRF middleware leaves this
// path to it. The auth middleware skips it too (isLoginRoute), so it
// renews no cookie: the handler reads the session itself (cookieSession),
// and a re-authentication sets one gs_session cookie, the new one.
func (s *Server) handleReauth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	next := nextpath.Safe(r.PostFormValue("next"))
	_, sess, u, ok := s.cookieSession(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusSeeOther)
		return
	}
	if sess.Recovery() {
		// Its user has no method to re-authenticate with; the recovery
		// page adds one.
		http.Redirect(w, r, recoverPath, http.StatusSeeOther)
		return
	}
	// The form is a page navigation, so a refusal goes back to the page
	// with its code rather than a JSON error: a form from before the
	// session rotated (another tab re-authenticated) carries an old token.
	got := r.PostFormValue("csrf")
	if sess.CSRFToken == "" || got == "" || subtle.ConstantTimeCompare([]byte(sess.CSRFToken), []byte(got)) != 1 {
		http.Redirect(w, r, reauthPageURL(next, "csrf_invalid"), http.StatusSeeOther)
		return
	}
	m, ok := s.signInMethods().Get(r.PostFormValue("method"))
	if !ok {
		http.Redirect(w, r, reauthPageURL(next, "invalid_request"), http.StatusSeeOther)
		return
	}
	if has, err := m.Has(r.Context(), u); err != nil {
		writeInternalErr(r.Context(), w, "reauth", err)
		return
	} else if !has {
		http.Redirect(w, r, reauthPageURL(next, "invalid_request"), http.StatusSeeOther)
		return
	}
	step, err := m.BeginReauth(w, r, methods.Reauth{User: u, Next: next})
	var refused methods.Refused
	if errors.As(err, &refused) {
		log.InfoContext(r.Context(), "re-authentication refused", "handle", u.Handle, "method", m.Name(), "err", err)
		http.Redirect(w, r, reauthPageURL(next, refused.Code), http.StatusSeeOther)
		return
	}
	if err != nil {
		s.oauthStartFailed(w, err)
		return
	}
	if step.Proof != nil {
		s.finishReauth(w, r, u.ULID, *step.Proof, next)
		return
	}
	http.Redirect(w, r, step.Redirect, http.StatusSeeOther)
}

// finishReauth ends a re-authentication started for the user forULID: the
// browser's session must still be that user's, and the proof must be of
// that same account, or it is reauth_wrong_account. A good one mints a new
// session (a fresh id with authed_at now; the old one is revoked) and goes
// on to next.
func (s *Server) finishReauth(w http.ResponseWriter, r *http.Request, forULID string, proof methods.Proof, next string) {
	_, _, u, ok := s.cookieSession(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(nextpath.Safe(next)), http.StatusSeeOther)
		return
	}
	if forULID != u.ULID {
		// The browser signed in as someone else while the provider round
		// trip was out.
		proof = methods.Proof{Method: proof.Method}
	}
	if err := proof.Check(u.ULID); err != nil {
		log.WarnContext(r.Context(), "re-authentication proved another account",
			"handle", u.Handle, "method", proof.Method, "proved", proof.UserULID, "ip", clientIP(r))
		s.auditAuth(r.Context(), u.ULID, "auth.reauth_wrong_account", map[string]any{
			"method": proof.Method, "proved": proof.UserULID,
		})
		http.Redirect(w, r, reauthPageURL(next, "reauth_wrong_account"), http.StatusSeeOther)
		return
	}
	if _, err := s.mintSession(w, r, sessionMint{User: u, Method: proof.Method, Event: "reauth"}); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint session")
		return
	}
	s.auditAuth(r.Context(), u.ULID, "auth.reauth", map[string]any{"method": proof.Method})
	http.Redirect(w, r, nextpath.Safe(next), http.StatusSeeOther)
}

// auditAuth writes an auth.* row for the user it is about, who is also the
// actor.
func (s *Server) auditAuth(ctx context.Context, userULID, action string, args map[string]any) {
	if err := s.auditWriter().Write(ctx, adminstate.AuditRecord{
		ActorULID: userULID, Action: action, TargetType: "user", TargetID: userULID, Args: args,
	}); err != nil {
		log.ErrorContext(ctx, "auth audit write failed", "action", action, "err", err)
	}
}

// authCOP refuses cross-origin POSTs to the auth endpoints that have no
// session CSRF token to check (dev login and the signup confirm are
// anonymous; a re-authentication's form token rides along with it), by
// the browser's Sec-Fetch-Site and Origin headers.
var authCOP = http.NewCrossOriginProtection()

// crossOriginProtected wraps an auth POST in authCOP.
func crossOriginProtected(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := authCOP.Check(r); err != nil {
			w.Header().Set("Cache-Control", "no-store")
			writeErr(w, http.StatusForbidden, "cross_origin", "")
			return
		}
		next(w, r)
	}
}
