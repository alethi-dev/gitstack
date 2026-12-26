package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

// Request authentication. The auth middleware resolves Bearer tokens, git
// Basic credentials, and browser session cookies into the request-context
// user; per-route gates (requirePerm, requireAdmin, requireAuth — see
// authz_middleware.go) decide what an anonymous caller may do. deny and its
// path classifiers shape the unauthenticated response per audience.

// withOrgMemberships loads u's org roles onto the request-scoped User so the
// pure authz checks can consult them, mirroring how GitHubInstallations rides
// on the struct. One indexed org_members query per authenticated request; u
// is the store's fresh per-lookup copy, so mutating it here is safe. A nil
// org-member store (tests that never call WithOrgMembers) means no
// memberships, never an error.
func (s *Server) withOrgMemberships(ctx context.Context, u *users.User) *users.User {
	if u != nil && s.orgMembers != nil {
		u.OrgMemberships = s.orgMembers.MembershipsFor(ctx, u.ULID)
	}
	return u
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /login and /logout bypass auth entirely; the login handler
		// itself decides what to do with already-authed callers. Static
		// assets (CSS/JS bundles) are public too — they carry no secrets,
		// the browser fetches them before any session exists, and gating
		// them would pop a Basic-auth dialog on the public login page.
		if isLoginRoute(r.URL.Path) || isPublicAsset(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// While the ready gate is closed the health and ready checks are
		// the requests that get through, and the credentials they may carry
		// must not be looked up: the user and device tables may not be
		// migrated yet, or the database may be down. The checks are public
		// and read no user.
		if (r.URL.Path == healthPath || r.URL.Path == readyPath) && s.ready != nil && !s.ready.Ready() {
			next.ServeHTTP(w, r)
			return
		}

		// 1. Bearer header.
		if token := bearerToken(r); token != "" {
			s.authDeviceToken(w, r, token, "bearer", next)
			return
		}

		// 2. Basic auth (used by the git CLI): the password is the token.
		if _, pw, ok := r.BasicAuth(); ok && pw != "" {
			s.authDeviceToken(w, r, pw, "basic", next)
			return
		}

		// 3. Cookie session. A present cookie that fails to resolve is
		//    treated as anonymous AFTER we strip it from the browser, so
		//    the client doesn't keep sending a dead session id on every
		//    subsequent request.
		//    A session that could not be read (the database did not
		//    answer) may well be live: the cookie stays, and only this
		//    request is anonymous.
		if c, err := r.Cookie(sessions.CookieName); err == nil && c.Value != "" {
			sess, ok, readErr := s.sessions.Lookup(r.Context(), c.Value)
			if ok {
				// A disabled user's session resolves but is rejected: fall
				// through to clear the cookie and treat as anonymous.
				if u, found := s.users.ByULID(r.Context(), sess.UserULID); found && !u.Disabled {
					// A recovery link's session reaches only the
					// recovery page and the ways to add a method.
					if sess.Recovery() && !recoveryAllows(r.URL.Path) {
						recoveryGate(w, r)
						return
					}
					// A session in use stays signed in: past its halfway
					// mark it is renewed, and the cookie follows. The
					// renewal is spent only on a response that can carry
					// its cookie (renewOnPrivate): Renew is one-shot, so
					// renewing on a publicly cacheable response, whose
					// Set-Cookie is dropped, would leave the browser
					// cookie to expire under a live session. A handler
					// that writes nothing skips the renewal, which is
					// harmless: nothing changed on the server, and the
					// next request renews.
					inner := w
					w = &renewOnPrivate{ResponseWriter: w, renew: func() {
						if exp, ok := s.sessions.Renew(r.Context(), c.Value); ok {
							setSessionCookie(inner, r, c.Value, int(time.Until(exp).Seconds()))
						}
					}}
					ctx := context.WithValue(r.Context(), ctxKeyUser, s.withOrgMemberships(r.Context(), u))
					ctx = context.WithValue(ctx, ctxKeyAuthVia, "cookie")
					ctx = context.WithValue(ctx, ctxKeyCSRFToken, sess.CSRFToken)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
			}
			// Session expired, missing, or user deleted. Clear the
			// stale cookie and fall through as anonymous.
			if readErr == nil {
				setSessionCookie(w, r, "", -1)
			}
		}

		// 4. No credentials (or stripped cookie). Mark the request as
		//    anonymous and pass through. Per-route gates (requirePerm,
		//    requireAdmin, requireAuth) decide whether nil-user is OK.
		ctx := context.WithValue(r.Context(), ctxKeyAuthVia, "anonymous")
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// authDeviceToken resolves a Bearer or Basic token to its user and serves
// next as that user, recording via as the auth method and, for an agent's
// token, that it is one (AgentToken). A PRESENT credential
// MUST resolve: we never fall through to anonymous after the caller asserted
// credentials, because doing so would mask token misconfiguration on the
// client side. An unknown token, a missing user or a disabled user is denied.
func (s *Server) authDeviceToken(w http.ResponseWriter, r *http.Request, token, via string, next http.Handler) {
	if via == "bearer" && isActionsOIDCRequest(r, token) {
		s.authActionsOIDC(w, r, token, next)
		return
	}
	if integrations.IsToken(token) {
		s.authIntegrationToken(w, r, token, next)
		return
	}
	if scopedtokens.IsToken(token) {
		s.authScopedToken(w, r, token, via, next)
		return
	}
	d, ok := s.devices.ByTokenHash(r.Context(), auth.HashToken(token))
	if !ok {
		s.deny(w, r)
		return
	}
	u, ok := s.users.ByULID(r.Context(), d.UserULID)
	if !ok || u.Disabled {
		s.deny(w, r)
		return
	}
	if err := s.devices.Touch(r.Context(), d.ULID, time.Now(), clientIP(r)); err != nil {
		log.InfoContext(r.Context(), "devices.Touch failed; continuing",
			"device_ulid", d.ULID, "err", err)
	}
	s.recordClientVersion(r, d)
	ctx := context.WithValue(r.Context(), ctxKeyUser, s.withOrgMemberships(r.Context(), u))
	ctx = context.WithValue(ctx, ctxKeyAuthVia, via)
	if d.Agent {
		ctx = context.WithValue(ctx, ctxKeyAgent, true)
	}
	next.ServeHTTP(w, r.WithContext(ctx))
}

// isLoginRoute returns true if path is exempt from the auth middleware.
// /login (GET form, POST handler) must be reachable unauthenticated;
// /logout must be reachable so that a stale-cookie holder can clear it.
// The Phase D OAuth routes (/auth/github/start, /auth/github/callback)
// are also the auth path so they bypass the gate, and so do /auth/reauth
// and /auth/github/link, which read the session cookie themselves, the OIDC
// routes likewise, the anonymous passkey ceremonies, /auth/link, the
// recovery link's use, and /auth/recovery-code, a recovery code's.
func isLoginRoute(path string) bool {
	switch path {
	case "/login", "/logout",
		"/auth/github/start", "/auth/github/callback",
		"/auth/dev/login", "/auth/reauth", "/auth/github/link", "/auth/link",
		"/auth/recovery-code",
		"/auth/oidc/start", "/auth/oidc/callback", "/auth/oidc/link",
		"/auth/passkey/signin/begin", "/auth/passkey/signin/finish",
		"/auth/passkey/signup/begin", "/auth/passkey/signup/finish",
		"/setup", "/auth/passkey/setup/begin", "/auth/passkey/setup/finish",
		"/hooks/github", "/hooks/stripe":
		return true
	}
	return isCIHookPath(path)
}

// bearerToken returns the token from an Authorization: Bearer ... header
// or "" if absent.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return ""
	}
	return strings.TrimPrefix(h, "Bearer ")
}

// clientIP returns the request's client IP: the first address that isn't
// one of the proxies in front of us (GITSTACK_TRUSTED_PROXIES, see
// clientip.From). Keys the per-IP rate limits and devices.Touch on every
// authenticated request.
func clientIP(r *http.Request) string { return clientip.From(r) }

// deny emits an unauthenticated response tailored to the caller:
//   - Browser HTML routes get a 302 to /login?next=<encoded path> — except
//     htmx requests (HX-Request: true), which get a 204 with an HX-Redirect
//     header to the same target. A boosted XHR follows the 302 transparently
//     and htmx would swap the login document into the page, leaving its
//     inline scripts CSP-dead (their nonce belongs to the login response,
//     not the current document's CSP header); HX-Redirect makes the browser
//     navigate instead, same split as orgSettingsAccess in
//     ui/server/handlers_org_settings.go.
//   - Git smart-HTTP routes (.git/...) get a 401 with a Basic challenge,
//     since the git CLI authenticates via Basic and needs the header to
//     prompt for / send credentials.
//   - Everything else (the JSON API) gets a plain 401 envelope with NO
//     WWW-Authenticate header — API clients send Bearer proactively, and
//     omitting the challenge prevents browsers from popping a native
//     username/password dialog on stray fetches.
//
// A request whose client has gone away gets the client-closed status
// instead: its credential lookups failed on the canceled context, which
// says nothing about the credential.
func (s *Server) deny(w http.ResponseWriter, r *http.Request) {
	if r.Context().Err() != nil {
		writeClientClosed(w)
		return
	}
	if isHTMLRoute(r.URL.Path) {
		next := url.QueryEscape(r.URL.Path)
		if r.URL.RawQuery != "" {
			next = url.QueryEscape(r.URL.Path + "?" + r.URL.RawQuery)
		}
		target := "/login?next=" + next
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if isGitRoute(r.URL.Path) {
		w.Header().Set("WWW-Authenticate", `Basic realm="gitstack"`)
	}
	writeErr(w, 401, "unauthorized", "")
}

// isPublicAsset reports whether path serves static, non-secret assets
// (CSS/JS bundles) that must load without authentication.
func isPublicAsset(path string) bool {
	return strings.HasPrefix(path, "/static/") ||
		strings.HasPrefix(path, "/assets/") ||
		// Share cards: the committed ones and the repo and profile cards
		// ui/server draws. Public and CDN-cached, so no credentials are
		// read and no session cookie is set on them.
		strings.HasPrefix(path, "/og/") ||
		path == "/favicon.svg" ||
		path == "/og-default.png" ||
		path == "/install.sh"
}

// isGitRoute reports whether path is a git smart-HTTP endpoint
// (/{ns}/{name}.git/...), the only audience that should receive a Basic
// auth challenge.
func isGitRoute(path string) bool {
	return strings.HasSuffix(path, ".git") || strings.Contains(path, ".git/")
}

// isSecureRequest reports whether the request arrived over TLS, at the
// server or at a proxy it trusts (clientip.Secure). A duplicate of
// ui/server.isSecureRequest, kept local so httpapi does not depend on the
// ui package.
func isSecureRequest(r *http.Request) bool { return clientip.Secure(r) }

// setSessionCookie sets (maxAge > 0) or expires (maxAge < 0) the session cookie.
func setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessions.CookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
}

// isHTMLRoute returns true if path should receive a 302→/login on
// unauthenticated responses. API, git smart-HTTP and public asset paths
// stay machine-friendly (401/403 JSON). Used by deny and recoveryGate.
func isHTMLRoute(path string) bool {
	return !strings.HasPrefix(path, "/api/") && !isPublicAsset(path) && !isGitRoute(path)
}
