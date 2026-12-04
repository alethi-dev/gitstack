package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The recovery login link's pages (docs/design/2026-11-01-sign-in.md,
// "Recovery login link"). /login/link is where `gitstack-server admin
// login-link` sends the person: its Continue POSTs to /auth/link
// (internal/server/httpapi, recovery.go), which signs in to a recovery
// session and sends the browser to /settings/recover. That page is all a
// recovery session reaches (the auth middleware sends every other page
// here) until it adds a sign-in method, which completes the recovery.
// Neither page loads analytics, and both ask not to be cached or named in
// a Referer.

const (
	loginLinkPath = "/login/link"
	recoverPath   = "/settings/recover"
)

// recoveryHeaders are both pages' headers: not cached, framed or named in
// a Referer.
func recoveryHeaders(w http.ResponseWriter) {
	noFraming(w)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// handleLoginLinkPage serves GET /login/link[?err=<code>].
func (s *Server) handleLoginLinkPage(w http.ResponseWriter, r *http.Request) {
	recoveryHeaders(w)
	d := views.LoginLinkData{}
	if code := r.URL.Query().Get("err"); code != "" {
		d.ErrCode, d.ErrMsg = code, loginLinkErrMessage(code)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.LoginLinkPage(d).Render(r.Context(), w)
}

// loginLinkErrMessage is the link page's note for a refused Continue.
func loginLinkErrMessage(code string) string {
	switch code {
	case "account_disabled":
		return "This account is disabled."
	default:
		// link_invalid: unknown, used and expired links are one answer.
		return "This link has expired or was already used. Ask the server's operator for a new one."
	}
}

// handleRecoverPage serves GET /settings/recover[?err=<code>]: the ways
// the recovery session's account can add a sign-in method, the "Sign out
// every device" box, and Sign out. A session that is not a recovery's
// goes to Settings; no session goes to sign in.
func (s *Server) handleRecoverPage(w http.ResponseWriter, r *http.Request) {
	recoveryHeaders(w)
	user, sess, ok := s.currentSession(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !sess.Recovery() {
		http.Redirect(w, r, "/settings#"+signInSection, http.StatusFound)
		return
	}
	sign, ok := s.settingsSignInData(r.Context(), user, time.Now(), "", sess.CSRFToken)
	if !ok {
		s.serverError(w, r, "list sign-in methods", errors.New("identities unavailable"))
		return
	}
	d := views.RecoverData{
		Handle: user.Handle, CSRF: sess.CSRFToken, Passkeys: sign.Passkeys,
		KeepDevices: keepDevices(r),
		Offered:     offersMethodToAdd(s.signInMethods()),
		// An admin, or one the link makes an admin, is shown what gives
		// a server with nothing to add a method.
		Setup: user.IsAdmin || sess.Restricted == sessions.RestrictedRecoveryAdmin,
	}
	for _, a := range sign.Add {
		d.Add = append(d.Add, views.RecoverAdd{Method: a.Method, Label: a.Label, Action: a.Action, Provider: a.Provider})
	}
	if code := r.URL.Query().Get("err"); code != "" {
		d.ErrCode = code
		if d.ErrMsg = signInErrMessage(code, user.GitHubLogin, s.oidcLabel()); d.ErrMsg == "" {
			d.ErrMsg = "Couldn't add that sign-in method. Try again."
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = views.RecoverPage(d).Render(r.Context(), w)
}

// handleRecoverDevices serves POST /settings/recover/devices, the "Sign
// out every device" box's change (htmx, the session's CSRF header). The
// choice rides in a cookie to the request that completes the recovery,
// which may come back from GitHub or the OIDC provider; ticked is the
// default, so ticking it clears the cookie.
func (s *Server) handleRecoverDevices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, sess, ok := s.currentSession(r)
	if !ok || !sess.Recovery() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Over https the __Host- name: Secure, Path=/ and no Domain, so no
	// sibling host can plant the choice.
	secure := isSecureRequest(r)
	c := &http.Cookie{
		Name: sessions.RecoveryDevicesCookieName(secure), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secure,
	}
	if r.PostFormValue("devices") == "1" {
		c.MaxAge = -1
	} else {
		c.Value, c.MaxAge = sessions.RecoveryKeepDevices, int(sessions.RecoveryTTL.Seconds())
	}
	http.SetCookie(w, c)
	w.WriteHeader(http.StatusNoContent)
}

// keepDevices reports whether this browser unticked the box, read as the
// completion reads it (sessions.KeepDevicesChosen).
func keepDevices(r *http.Request) bool {
	return sessions.KeepDevicesChosen(r, isSecureRequest(r))
}

// offersMethodToAdd reports whether set has a method an account can add:
// passkeys, GitHub or the OIDC provider (dev login is none).
func offersMethodToAdd(set methods.Set) bool {
	for _, name := range []string{methods.Passkey, methods.GitHub, methods.OIDC} {
		if _, ok := set.Get(name); ok {
			return true
		}
	}
	return false
}
