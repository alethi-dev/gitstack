package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The recovery login link (docs/design/2026-11-01-sign-in.md, "Recovery
// login link"). `gitstack-server admin login-link` prints
// /login/link#<token>; the page (ui/server) moves the fragment into a form
// that POSTs here. A good token signs in to a recovery session
// (sessions.Session.Recovery), which reaches only the recovery page
// (/settings/recover), the endpoints that add a sign-in method, and
// /logout. Adding a method that works here completes the recovery
// (completeRecovery): only then does --admin apply, the session rotate,
// the user's other sessions end and their gs login devices go, unless the
// recovery page's "Sign out every device and token" box was unticked.

const (
	// recoverPath is the recovery page.
	recoverPath = "/settings/recover"
	// loginLinkPagePath is the page a link opens, where refusals land.
	loginLinkPagePath = "/login/link"
	// codeLinkInvalid is every token that signs in no one: unknown, used
	// or expired.
	codeLinkInvalid = "link_invalid"
	// codeRecoveryIncomplete is an API request from a recovery session.
	codeRecoveryIncomplete = "recovery_incomplete"
)

// WithLoginLinks sets the store recovery links are used from. Without one
// every link is link_invalid.
func (s *Server) WithLoginLinks(ls *loginlinks.Store) { s.loginLinks = ls }

// handleLoginLinkUse serves POST /auth/link, the link page's Continue: the
// form's token, spent in one statement, signs in to a recovery session.
// Anonymous (the person cannot sign in), so cross-origin protection and
// the auth tier stand in for a session's CSRF token; the token never
// travels in a URL.
func (s *Server) handleLoginLinkUse(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.loginLinks == nil {
		http.Redirect(w, r, loginLinkPagePath+"?err="+codeLinkInvalid, http.StatusSeeOther)
		return
	}
	link, err := s.loginLinks.Use(r.Context(), r.PostFormValue("token"))
	if errors.Is(err, loginlinks.ErrInvalid) {
		log.InfoContext(r.Context(), "recovery link refused", "ip", clientIP(r))
		http.Redirect(w, r, loginLinkPagePath+"?err="+codeLinkInvalid, http.StatusSeeOther)
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "login_link", err)
		return
	}
	u, ok := s.users.ByULID(r.Context(), link.UserULID)
	if !ok {
		http.Redirect(w, r, loginLinkPagePath+"?err="+codeLinkInvalid, http.StatusSeeOther)
		return
	}
	restricted := sessions.RestrictedRecovery
	if link.Admin {
		restricted = sessions.RestrictedRecoveryAdmin
	}
	_, err = s.mintSession(w, r, sessionMint{User: u, Method: signInRecovery, Event: "login", Restricted: restricted})
	if errors.Is(err, errAccountDisabled) {
		http.Redirect(w, r, loginLinkPagePath+"?err=account_disabled", http.StatusSeeOther)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "mint session")
		return
	}
	// The box starts ticked: a choice left from another recovery in this
	// browser does not carry over.
	clearRecoveryDevicesCookie(w, r)
	log.InfoContext(r.Context(), "recovery link used", "handle", u.Handle, "admin", link.Admin, "ip", clientIP(r))
	s.auditAuth(r.Context(), u.ULID, "auth.login_link_used", map[string]any{"admin": link.Admin})
	http.Redirect(w, r, recoverPath, http.StatusSeeOther)
}

// recoveryAllows reports whether a recovery session may reach path through
// the auth middleware: the recovery page and its form, the link page (a
// newer link), and adding a passkey. The other ways to add a method
// (/auth/github/link, /auth/oidc/link and their callbacks) and /logout
// skip the middleware and read the session themselves. The plan also lets
// an admin's recovery session reach the OIDC and GitHub settings on a
// server with no method to add; no such page exists yet (the sign-in
// methods are environment variables), so the recovery page lists the
// variables instead, and the page joins this list when it is built.
func recoveryAllows(path string) bool {
	switch path {
	case recoverPath, recoverPath + "/devices", loginLinkPagePath,
		"/auth/passkey/register/begin", "/auth/passkey/register/finish":
		return true
	}
	return false
}

// recoveryGate answers a recovery session's request for anything
// recoveryAllows does not: a page goes to the recovery page (an htmx
// request by HX-Redirect), carrying a sign-in method link's refusal (the
// settings section's sign_in_err) as the page's err; the API and git are
// refused 403 recovery_incomplete.
func recoveryGate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isHTMLRoute(r.URL.Path) {
		writeErr(w, http.StatusForbidden, codeRecoveryIncomplete, "Add a sign-in method to finish recovering this account.")
		return
	}
	target := recoverPath
	if code := r.URL.Query().Get("sign_in_err"); code != "" {
		target += "?err=" + url.QueryEscape(code)
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// mayAddMethod reports whether sess may add a sign-in method at now: its
// sign-in is recent (within sessions.RecentAuth), or it is a recovery
// session, which cannot re-authenticate (its user has no method to do it
// with) and lasts only sessions.RecoveryTTL.
func mayAddMethod(sess sessions.Session, now time.Time) bool {
	return sess.Recovery() || sess.AuthedWithin(now, sessions.RecentAuth)
}

// completeRecovery finishes a recovery once the session's user has added
// method, a sign-in method that works here: the session rotates to an
// ordinary one, then --admin applies, every other session of the user's ends,
// and their gs login devices are revoked unless the recovery page's box
// was unticked. A failed revocation is logged and audited, not a failed
// recovery: the method is added either way.
func (s *Server) completeRecovery(w http.ResponseWriter, r *http.Request, u *users.User, sess sessions.Session, method string) error {
	ctx := r.Context()
	admin := sess.Restricted == sessions.RestrictedRecoveryAdmin
	// The ordinary session first: a mint that fails leaves the
	// restricted session as it was, and no admin made on it.
	u, sid, err := s.mintSessionID(w, r, sessionMint{User: u, Method: signInRecovery})
	if err != nil {
		return err
	}
	if admin && !u.IsAdmin {
		yes := true
		if next, err := s.users.SetAccess(ctx, u.ULID, users.AccessChange{Admin: &yes}); err != nil {
			// The method is added and the session ordinary; the audit
			// row records that --admin did not apply, and the operator
			// can mint another --admin link.
			log.ErrorContext(ctx, "recovery: make the account a site admin", "handle", u.Handle, "err", err)
			admin = false
		} else {
			u = next
			log.InfoContext(ctx, "recovery made the account a site admin", "handle", u.Handle)
		}
	}
	signedOut := true
	if err := s.sessions.DeleteByUserExcept(ctx, u.ULID, sid); err != nil {
		log.ErrorContext(ctx, "recovery: sign out other sessions", "handle", u.Handle, "err", err)
		signedOut = false
	}
	revoked, scoped := 0, int64(0)
	var scopedErr error
	if !sessions.KeepDevicesChosen(r, isSecureRequest(r)) {
		revoked, scoped, scopedErr = s.revokeDevices(ctx, u.ULID)
	}
	clearRecoveryDevicesCookie(w, r)
	args := map[string]any{
		"method": method, "admin": admin, "sessions_revoked": signedOut, "devices_revoked": revoked,
		"scoped_tokens_revoked": scoped,
	}
	if scopedErr != nil {
		// Recovery still completes, as it does when signing out the
		// other sessions fails; the row records that the tokens stayed.
		args["scoped_tokens_failed"] = true
	}
	s.auditAuth(ctx, u.ULID, "auth.recovery_complete", args)
	return nil
}

// revokeDevices revokes every gs login device of the user's, and every
// scoped token they made, and returns how many of each went. A device
// that fails to go is logged and skipped; the error is the scoped
// tokens' delete failing, when none of them went.
func (s *Server) revokeDevices(ctx context.Context, userULID string) (int, int64, error) {
	revoked := 0
	for _, d := range s.devices.ByUser(ctx, userULID) {
		if err := s.devices.Delete(ctx, d.ULID); err != nil && !errors.Is(err, devices.ErrNotFound) {
			log.ErrorContext(ctx, "recovery: revoke device", "device", d.ULID, "err", err)
			continue
		}
		revoked++
	}
	scoped, err := s.revokeScopedTokens(ctx, userULID)
	return revoked, scoped, err
}

// clearRecoveryDevicesCookie forgets the box's choice, under the name of
// the request's scheme (the __Host- one must be cleared as Secure).
func clearRecoveryDevicesCookie(w http.ResponseWriter, r *http.Request) {
	secure := isSecureRequest(r)
	http.SetCookie(w, &http.Cookie{
		Name: sessions.RecoveryDevicesCookieName(secure), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure,
	})
}
