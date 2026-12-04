package httpapi

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// csrf enforces a per-session CSRF token on mutating verbs for
// cookie-authed requests. Bearer and Basic auth are exempt (those
// schemes are used by CLI clients that are not subject to cross-site
// request attacks). Safe verbs (GET/HEAD/OPTIONS) pass through.
//
// /login and /logout are exempt: login POST is unauthenticated entirely
// (no session yet), and a CSRF-forged logout is at most annoying since
// its only effect is to delete the caller's own session.
//
// /api/subscribe is exempt: the marketing waitlist form POSTs cross-origin
// and the handler ignores cookies entirely (its only gates are an IP rate
// limit and email validation).
//
// /signup/confirm is exempt: the signup's last step is anonymous (no
// session yet, though a browser signed in elsewhere may carry one), and
// its route refuses cross-origin POSTs (authCOP); the pending signup it
// finishes is keyed by a SameSite=Lax cookie.
//
// /auth/reauth is exempt: its form leaves for a provider through a plain
// POST, which cannot set the header, so the handler checks the session's
// token in the form's csrf field instead, behind authCOP. /auth/github/link
// and /auth/oidc/link are exempt the same way. /auth/link, the recovery
// link's use, is anonymous like /signup/confirm, behind authCOP.
// /signup/link's form checks the session's token in its csrf field the same
// way, behind authCOP.
//
// The anonymous passkey ceremonies (/auth/passkey/signin/* and
// /auth/passkey/signup/*) are exempt like /signup/confirm: no session yet,
// cross-origin protection on the route, and the ceremony key in a
// SameSite=Strict cookie.
//
// The setup wizard's /setup and its admin ceremony are exempt the same
// way: they answer only a server with no users, so no session exists, and
// the ceremony is cross-origin protected.
//
// /hooks/github is exempt: GitHub authenticates deliveries via HMAC
// (X-Hub-Signature-256), not cookies, and cannot send a CSRF token.
//
// /hooks/stripe is exempt for the same reason: Stripe authenticates
// deliveries via its own Stripe-Signature scheme, not cookies.
//
// /_ingest/* is exempt: posthog-js POSTs analytics events there with no
// CSRF token; the proxy strips cookies before forwarding, so a forged
// request can't do anything a direct call to PostHog couldn't.
//
// The expected token is read from the request context (populated by
// the auth middleware when a session cookie validates); the actual
// token is read from the X-CSRF-Token header. On mismatch the
// middleware returns the canonical 403 error envelope with code
// "csrf_invalid".
func (s *Server) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" || r.URL.Path == "/logout" || r.URL.Path == "/api/subscribe" ||
			r.URL.Path == "/signup/confirm" || r.URL.Path == "/auth/reauth" || r.URL.Path == "/auth/github/link" ||
			r.URL.Path == "/auth/oidc/link" || r.URL.Path == "/auth/link" || r.URL.Path == "/signup/link" ||
			isAnonymousPasskeyPath(r.URL.Path) ||
			r.URL.Path == "/hooks/github" || r.URL.Path == "/hooks/stripe" || isCIHookPath(r.URL.Path) ||
			strings.HasPrefix(r.URL.Path, "/_ingest/") {
			next.ServeHTTP(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		via, _ := r.Context().Value(ctxKeyAuthVia).(string)
		if via != "cookie" {
			next.ServeHTTP(w, r)
			return
		}
		want, _ := r.Context().Value(ctxKeyCSRFToken).(string)
		got := r.Header.Get("X-CSRF-Token")
		if want == "" || got == "" || subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
			writeErr(w, http.StatusForbidden, "csrf_invalid", "CSRF token missing or invalid")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isAnonymousPasskeyPath reports whether path is a passkey sign-in or
// signup ceremony, which have no session to hold a CSRF token.
func isAnonymousPasskeyPath(path string) bool {
	switch path {
	case "/auth/passkey/signin/begin", "/auth/passkey/signin/finish",
		"/auth/passkey/signup/begin", "/auth/passkey/signup/finish",
		"/setup", "/auth/passkey/setup/begin", "/auth/passkey/setup/finish":
		return true
	}
	return false
}
