package server

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	"github.com/alethi-dev/gitstack/ui/views"
)

// currentUser returns the user + CSRF token bound to the cookie
// session on r, if any. Returns (nil, "", false) when there is no
// session cookie, the session is expired, or the bound user has been
// deleted or disabled.
//
// HTML pages are cookie-only by design. Bearer/Basic-auth callers
// hitting an HTML page get redirected to /login like cookie-less
// requests — matching the existing `deny` behavior in the server
// package for unauth HTML routes.
func (s *Server) currentUser(r *http.Request) (*users.User, string, bool) {
	u, sess, ok := s.currentSession(r)
	return u, sess.CSRFToken, ok
}

// currentSession is currentUser with the whole session: its CSRF token,
// and when its user last proved who they are (AuthedAt).
func (s *Server) currentSession(r *http.Request) (*users.User, sessions.Session, bool) {
	c, err := r.Cookie(sessions.CookieName)
	if err != nil || c.Value == "" {
		return nil, sessions.Session{}, false
	}
	sess, ok := s.opts.Sessions.Get(r.Context(), c.Value)
	if !ok {
		return nil, sessions.Session{}, false
	}
	u, found := s.opts.Users.ByULID(r.Context(), sess.UserULID)
	if !found {
		return nil, sessions.Session{}, false
	}
	// Disabled users must not pass SSR auth either — the JSON API middleware
	// already rejects them, so without this an admin-disabled tester could
	// still load HTML pages with their existing session cookie.
	if u.Disabled {
		return nil, sessions.Session{}, false
	}
	// Load org roles onto the viewer so authz can consult them, mirroring the
	// JSON API's auth middleware (the SSR pages resolve their user separately,
	// so both auth paths must populate it). One indexed query; u is the
	// store's fresh per-lookup copy, so mutating it is safe.
	if s.opts.OrgMembers != nil {
		u.OrgMemberships = s.opts.OrgMembers.MembershipsFor(r.Context(), u.ULID)
	}
	return u, sess, true
}

// handleLogin renders the GitHub OAuth login page. Already-authed
// callers short-circuit to safeNext(?next).
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.setupOpen(r) {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}
	if user, _, ok := s.currentUser(r); ok {
		next := safeNext(r.URL.Query().Get("next"))
		http.Redirect(w, r, s.loginRedirectTarget(r, user, next), http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	encoded := url.QueryEscape(safeNext(r.URL.Query().Get("next")))
	errCode := r.URL.Query().Get("err")
	// Forward the landing visit's attribution to /auth/github/start so a
	// signup can be attributed: its campaign tags (a Sign in click from a
	// tagged page carries them only in the Referer), else the referring
	// site a site page's Sign up link passes as ref.
	// A failed or cancelled GitHub sign-in lands back here with GitHub as the
	// Referer. That is our own OAuth round trip, not where the visitor came
	// from, so the Referer is ignored; an explicit ref still passes.
	attrReq := r
	if errCode != "" {
		attrReq = r.Clone(r.Context())
		attrReq.Header.Del("Referer")
	}
	campaign := analytics.LandingAttribution(attrReq)
	signupOpen := s.opts.SignupOpen != nil && s.opts.SignupOpen(r)
	set := s.signInMethods()
	_, passkeys := set.Get(methods.Passkey)
	sso := ""
	if m, ok := set.Get(methods.OIDC); ok {
		sso = m.Label()
	}
	msg := oidcErrMessage(errCode, sso)
	if msg == "" {
		msg = queryErrMessage(errCode)
	}
	// link=1: a refused GitHub signup this browser keeps can still go to an
	// account the person has (the server sets it only when it can).
	linkGitHub := errCode != "" && r.URL.Query().Get("link") == "1"
	_ = views.LoginPage(encoded, campaign, errCode, msg, sso, s.githubSignInOn(), passkeys, signupOpen, s.opts.DevAuth, linkGitHub).Render(r.Context(), w)
}

func (s *Server) handleLoginContinue(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	user, _, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusFound)
		return
	}
	http.Redirect(w, r, s.loginRedirectTarget(r, user, next), http.StatusFound)
}

func (s *Server) loginRedirectTarget(r *http.Request, user *users.User, next string) string {
	namespace := "/" + url.PathEscape(user.Handle)
	if next == "/dashboard" {
		return namespace
	}
	if s.loginNextWould404(r, next) {
		return namespace
	}
	return next
}

func (s *Server) enableLoginNextProbe(handler http.Handler) {
	s.loginNextProbe = func(req *http.Request) int {
		rec := &statusOnlyResponseWriter{header: make(http.Header)}
		handler.ServeHTTP(rec, req)
		if rec.status == 0 {
			return http.StatusOK
		}
		return rec.status
	}
}

type statusOnlyResponseWriter struct {
	header http.Header
	status int
}

func (w *statusOnlyResponseWriter) Header() http.Header {
	return w.header
}

func (w *statusOnlyResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *statusOnlyResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return len(p), nil
}

func (s *Server) loginNextWould404(r *http.Request, next string) bool {
	if s.loginNextProbe == nil || !shouldProbeLoginNext(next) {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, next, nil)
	if err != nil {
		return false
	}
	req.Host = r.Host
	req.Header.Set("Accept", "text/html")
	for _, cookie := range r.Cookies() {
		req.AddCookie(cookie)
	}
	return s.loginNextProbe(req) == http.StatusNotFound
}

func shouldProbeLoginNext(next string) bool {
	u, err := url.Parse(next)
	if err != nil {
		return false
	}
	path := u.Path
	if path == "" || path == "/" || path == "/dashboard" || path == "/login" || strings.HasPrefix(path, "/login/") {
		return false
	}
	for _, prefix := range []string{"/api/", "/static/", "/assets/", "/auth/", "/github/"} {
		if strings.HasPrefix(path, prefix) {
			return false
		}
	}
	return true
}

// queryErrMessage maps the ?err=<code> query param into a human-
// readable banner string. Codes are emitted by the OAuth callback
// handler (see internal/server/httpapi/github_oauth.go).
func queryErrMessage(code string) string {
	switch code {
	case "":
		return ""
	case "cancelled":
		return "Sign-in was cancelled."
	case "signup_closed":
		return "This server is not accepting new signups."
	case "not_allowed":
		return "Your GitHub account is not on this server's allowlist."
	case "server_full":
		return "GitStack is at capacity. Join the waitlist and we will email you when a spot opens."
	case "invite_invalid":
		return "This invite link is invalid, already used, or expired. Ask your inviter for a new one."
	case "invite_required":
		return "Creating an account this way needs an invite."
	case "signup_throttled":
		return "Too many new accounts are being created right now. Please try again in a few minutes."
	case "github_not_sign_in":
		return "This GitHub account is connected to a GitStack account but is not one of its sign-in methods. Sign in another way."
	default:
		return "Sign-in failed."
	}
}

// oidcErrMessage is the banner for an OIDC sign-in's refusal code (the
// callback in internal/server/httpapi, oidc_signin.go), "" for any other
// code. provider is the provider's name.
func oidcErrMessage(code, provider string) string {
	if provider == "" {
		provider = "Single sign-on"
	}
	switch code {
	case "oidc_unavailable":
		return provider + " can't be reached right now. Try again in a minute."
	case "oidc_state_invalid":
		return "That sign-in expired or began in another browser. Try again."
	case "oidc_token_invalid":
		return provider + " sign-in failed. Try again."
	case "oidc_reauth_stale":
		return provider + " did not ask you to sign in again. Use another method."
	case "identity_taken":
		return "That " + provider + " account is a sign-in method for another GitStack account."
	}
	return ""
}

// handleLogout deletes the cookie's session (if any) and clears the
// cookie, then redirects to /login. Fails closed: when the durable
// session delete fails the session row would outlive a restart, so the
// logout must not present as successful — the cookie is left in place
// and the user can retry. It also empties the browser's cache for the
// site: per-file diffs are kept there for good (content-pinned URLs), and
// the next person at this browser must sign in to read them again.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessions.CookieName); err == nil && c.Value != "" {
		if err := s.opts.Sessions.Delete(r.Context(), c.Value); err != nil {
			s.serverError(w, r, "logout failed; please retry", err)
			return
		}
	}
	w.Header().Set("Clear-Site-Data", `"cache"`)
	http.SetCookie(w, &http.Cookie{
		Name:     sessions.CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
	http.Redirect(w, r, "/login", http.StatusFound)
}

// safeNext validates that next is a path on this server, by the rule the
// GitHub sign-in and app flows use too (nextpath.Safe); anything else
// becomes /dashboard to prevent open redirects.
func safeNext(next string) string {
	return nextpath.Safe(next)
}

// isSecureRequest reports whether the cookie should carry the Secure
// flag. True for TLS, at the server or at a proxy it trusts
// (clientip.Secure); false otherwise so the local plain-HTTP sandbox
// still works.
func isSecureRequest(r *http.Request) bool { return clientip.Secure(r) }
