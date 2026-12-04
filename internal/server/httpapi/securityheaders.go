package httpapi

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/ui/cspnonce"
)

// securityHeadersWith is the centralized browser security-header policy (#140).
// Every response gets sniffing/referrer/permissions hardening; HTML routes get
// a strict nonce-based CSP and machine routes (JSON API, git smart-HTTP,
// webhooks) get a deny-everything CSP. Handlers that need a *different* policy
// amend the header after this runs — the raw-blob handler layers its SVG
// sandbox directives onto the machine policy (svgResponseCSP), and
// frameAncestorsSelf and frameDemoSelf (ui/server) amend frame-ancestors from
// 'none' to 'self' on the embeddable pages: the branch and review views, and
// the demo repo's read-only pages the homepage frames. Pages' form-action
// also allows the origins formActions names (the OIDC provider's
// authorization endpoint, which a sign-in form's redirect goes to); nil
// names none.
func securityHeadersWith(formActions func() []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return securityHeadersHandler(next, formActions)
	}
}

func securityHeadersHandler(next http.Handler, formActions func() []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// Only meaningful over TLS; the reverse proxy (see
		// docs/operations/reverse-proxy.md) forwards the original scheme,
		// read only from a trusted proxy (clientip.Secure).
		// Never on a loopback host: HSTS pins the host name across every
		// port, so a local TLS server (the mkcert sandbox) answering on
		// localhost would force https onto every other localhost dev server
		// in that browser for a year.
		if clientip.Secure(r) && !loopbackHost(r.Host) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		var extra []string
		if formActions != nil {
			extra = formActions()
		}
		h.Set("Content-Security-Policy", cspFor(r, extra...))
		next.ServeHTTP(w, r)
	})
}

// cachePrivate is the Cache-Control every response starts with:
// browsers may keep a copy but must revalidate it, and shared caches (the
// CDN in front of production) must never store it.
const cachePrivate = "private, no-cache"

// privateCacheDefault sets cachePrivate on every response before any other
// layer runs, so auth redirects, recoverer 500s, and handlers that set no
// policy of their own are all covered. Without it a response carries no
// Cache-Control, and Cloudflare's default rules cache anything whose URL
// ends in a static extension (.svg, .png, .js, ...) by URL alone: a private
// repo's raw blob fetched once by its owner was then served to anyone who
// requested the same URL. Public assets opt back in by setting their own
// policy with Header().Set, which replaces this one.
//
// A response that opts in loses any Set-Cookie when its headers go out
// (sharedCacheWriter): the auth middleware renews or clears the session
// cookie on whatever request carries one, and a CDN that stored that
// cookie with a public response would hand one visitor's session to the
// next. Session renewal is deferred to renewOnPrivate, so a public
// response never spends it; this drop is the backstop for the clear
// cookie and any other Set-Cookie.
func privateCacheDefault(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cachePrivate)
		next.ServeHTTP(&sharedCacheWriter{ResponseWriter: w}, r)
	})
}

// sharedCacheWriter drops Set-Cookie from a response whose final
// Cache-Control lets a shared cache store it.
type sharedCacheWriter struct {
	http.ResponseWriter
	checked bool
}

func (w *sharedCacheWriter) check() {
	if w.checked {
		return
	}
	w.checked = true
	if h := w.Header(); sharedCacheable(h.Get("Cache-Control")) {
		h.Del("Set-Cookie")
	}
}

func (w *sharedCacheWriter) WriteHeader(code int) {
	w.check()
	w.ResponseWriter.WriteHeader(code)
}

func (w *sharedCacheWriter) Write(b []byte) (int, error) {
	w.check()
	return w.ResponseWriter.Write(b)
}

// Flush forwards to the underlying writer so SSE handlers keep working
// through the wrap (same reason as statusRecorder.Flush).
func (w *sharedCacheWriter) Flush() {
	w.check()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *sharedCacheWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// renewOnPrivate runs renew once, when the response's headers go out,
// and only when the final Cache-Control keeps shared caches from storing
// it, so a session renewal is never spent on a response whose Set-Cookie
// sharedCacheWriter would drop.
type renewOnPrivate struct {
	http.ResponseWriter
	renew func()
	done  bool
}

func (w *renewOnPrivate) check() {
	if w.done {
		return
	}
	w.done = true
	if !sharedCacheable(w.Header().Get("Cache-Control")) {
		w.renew()
	}
}

func (w *renewOnPrivate) WriteHeader(code int) {
	w.check()
	w.ResponseWriter.WriteHeader(code)
}

func (w *renewOnPrivate) Write(b []byte) (int, error) {
	w.check()
	return w.ResponseWriter.Write(b)
}

// Flush forwards to the underlying writer so SSE handlers keep working
// through the wrap (same reason as sharedCacheWriter.Flush).
func (w *renewOnPrivate) Flush() {
	w.check()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *renewOnPrivate) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// sharedCacheable reports whether a Cache-Control value lets a shared
// cache store the response: it says public, or gives shared caches a
// lifetime of their own (s-maxage).
func sharedCacheable(cc string) bool {
	for d := range strings.SplitSeq(cc, ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(d), "=")
		if strings.EqualFold(name, "public") || strings.EqualFold(name, "s-maxage") {
			return true
		}
	}
	return false
}

// loopbackHost reports whether a request Host (with or without a port)
// names this machine: localhost or a loopback IP literal.
func loopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// machineRoute reports whether the path serves programs rather than pages:
// the JSON API, webhook ingest, and git smart-HTTP. These get a
// deny-everything CSP — nothing under them may ever execute in a browser.
func machineRoute(path string) bool {
	return strings.HasPrefix(path, "/api/") ||
		strings.HasPrefix(path, "/hooks/") ||
		strings.Contains(path, ".git/")
}

// cspFor is r's policy; formActions are origins a page's forms may send
// the browser to beyond this server and GitHub.
func cspFor(r *http.Request, formActions ...string) string {
	if machineRoute(r.URL.Path) {
		return "default-src 'none'; frame-ancestors 'none'"
	}
	return pageCSP(r, formActions...)
}

// pageCSP is the policy every page gets, whatever its path: browserErrors
// gives it to the HTML error page it renders on an /api/ path too.
func pageCSP(r *http.Request, formActions ...string) string {
	// One policy for all page routes, console and site alike: "/" is the
	// homepage for anonymous viewers and the console home for signed-in
	// ones, and every font is self-hosted. Scripts stay restricted to
	// same-origin plus this request's nonce everywhere.
	return "default-src 'self'; " +
		"script-src 'self' 'nonce-" + cspnonce.FromContext(r.Context()) + "'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"font-src 'self'; " +
		// avatars.githubusercontent.com covers profile pictures; the rest are
		// the common README status-badge hosts (Go doc/report-card badges,
		// GitHub Actions workflow badges, shields.io, coverage badges) —
		// without them, badges in imported repos' READMEs silently fail to load.
		"img-src 'self' data: https://avatars.githubusercontent.com https://pkg.go.dev https://github.com https://img.shields.io https://goreportcard.com https://codecov.io; " +
		"connect-src 'self'; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		// github.com: /signup's form submits to /auth/github/start, which
		// redirects to GitHub's authorize page, and browsers apply
		// form-action to a form's redirects too.
		"form-action 'self' https://github.com" + formActionList(formActions) + "; " +
		"frame-ancestors 'none'"
}

// formActionList is origins as extra form-action sources, each a scheme
// and host only, with a leading space. One whose host is not a plain DNS
// name or IP address (a "*" or "," would widen the policy) is dropped.
func formActionList(origins []string) string {
	var b strings.Builder
	seen := map[string]bool{}
	for _, o := range origins {
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !oidc.PlainHost(u.Host) {
			continue
		}
		if src := u.Scheme + "://" + u.Host; !seen[src] {
			seen[src] = true
			b.WriteString(" " + src)
		}
	}
	return b.String()
}
