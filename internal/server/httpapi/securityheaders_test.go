package httpapi

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/ui/cspnonce"
)

func serveWithSecurityHeaders(t *testing.T, target string, secure bool) *httptest.ResponseRecorder {
	t.Helper()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if secure {
		req.TLS = &tls.ConnectionState{}
	}
	w := httptest.NewRecorder()
	// cspnonce runs outside securityHeadersWith in the real chain (server.go); the
	// CSP nonce test below depends on that ordering.
	cspnonce.Middleware(securityHeadersWith(nil)(inner)).ServeHTTP(w, req)
	return w
}

func TestSecurityHeadersOnPageRoutes(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/", "/login", "/terms", "/alice/site", "/alice/site/reviews/R1"} {
		w := serveWithSecurityHeaders(t, target, false)
		h := w.Header()
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s X-Content-Type-Options = %q", target, got)
		}
		if got := h.Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
			t.Errorf("%s Referrer-Policy = %q", target, got)
		}
		if h.Get("Permissions-Policy") == "" {
			t.Errorf("%s Permissions-Policy missing", target)
		}
		csp := h.Get("Content-Security-Policy")
		for _, directive := range []string{
			"default-src 'self'",
			"script-src 'self' 'nonce-",
			"style-src 'self' 'unsafe-inline';",
			// Fonts are self-hosted (ui/static/fonts); no third-party host.
			"font-src 'self';",
			"object-src 'none'",
			"frame-ancestors 'none'",
		} {
			if !strings.Contains(csp, directive) {
				t.Errorf("%s CSP missing %q: %s", target, directive, csp)
			}
		}
		// The nonce in the header must be the request's real nonce — an empty
		// 'nonce-' authorizes nothing and every inline script would break.
		if strings.Contains(csp, "'nonce-'") {
			t.Errorf("%s CSP has empty nonce: %s", target, csp)
		}
		if h.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s HSTS set on plain-HTTP request", target)
		}
	}
}

func TestSecurityHeadersOnMachineRoutes(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/api/v1/health", "/hooks/github", "/alice/site.git/info/refs"} {
		w := serveWithSecurityHeaders(t, target, false)
		if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
			t.Errorf("%s CSP = %q, want deny-everything", target, got)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s X-Content-Type-Options = %q", target, got)
		}
	}
}

func TestHSTSOnlyOverTLS(t *testing.T) {
	t.Parallel()
	w := serveWithSecurityHeaders(t, "/", true)
	if got := w.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=") {
		t.Errorf("HSTS = %q, want max-age over TLS", got)
	}
}

// With GITSTACK_TRUSTED_PROXIES set, X-Forwarded-Proto counts only from a
// listed proxy: a client that reaches the server directly cannot claim
// HTTPS.
func TestHSTSTrustsOnlyListedProxies(t *testing.T) {
	proxies, err := clientip.ParseProxies([]string{"private"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(proxies))
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for remote, want := range map[string]bool{"10.0.0.2:1000": true, "203.0.113.7:1000": false} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		cspnonce.Middleware(securityHeadersWith(nil)(inner)).ServeHTTP(w, req)
		if got := w.Header().Get("Strict-Transport-Security") != ""; got != want {
			t.Errorf("from %s: HSTS set = %v; want %v", remote, got, want)
		}
	}
}

// With GITSTACK_TRUSTED_PROXIES unset, X-Forwarded-Proto is ignored, so a
// client that reaches the server directly over http cannot claim HTTPS.
// A request that carries the Cloudflare origin secret came through the
// operator's proxies, so its X-Forwarded-Proto still counts: production
// keeps HSTS and Secure cookies with the setting unset.
func TestHSTSWithTrustedProxiesUnset(t *testing.T) {
	useOriginSecret(t)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for _, tc := range []struct {
		name   string
		secret string
		want   bool
	}{
		{name: "with the origin secret", secret: testOriginSecret, want: true},
		{name: "without it", want: false},
	} {
		req := prodRequest("/", "76.253.190.88", tc.secret)
		w := httptest.NewRecorder()
		clientip.StripOriginSecret(cspnonce.Middleware(securityHeadersWith(nil)(inner))).ServeHTTP(w, req)
		if got := w.Header().Get("Strict-Transport-Security") != ""; got != tc.want {
			t.Errorf("%s: HSTS set = %v; want %v", tc.name, got, tc.want)
		}
	}
}

func TestHSTSNeverOnLoopbackHosts(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for _, host := range []string{"localhost:20443", "LOCALHOST", "127.0.0.1:20443", "[::1]:20443", "127.0.0.2"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		cspnonce.Middleware(securityHeadersWith(nil)(inner)).ServeHTTP(w, req)
		if got := w.Header().Get("Strict-Transport-Security"); got != "" {
			t.Errorf("host %s: HSTS = %q, want none on loopback", host, got)
		}
	}
}

// READMEs commonly embed status badges from these hosts (pkg.go.dev, GitHub
// Actions workflow badges, shields.io, goreportcard.com, codecov.io); the
// CSP's img-src must allow them or badge images silently fail to load.
func TestCSPImgSrcAllowsCommonReadmeBadgeHosts(t *testing.T) {
	t.Parallel()
	w := serveWithSecurityHeaders(t, "/alice/site", false)
	csp := w.Header().Get("Content-Security-Policy")
	for _, host := range []string{
		"https://pkg.go.dev",
		"https://github.com",
		"https://img.shields.io",
		"https://goreportcard.com",
		"https://codecov.io",
	} {
		if !strings.Contains(csp, host) {
			t.Errorf("img-src missing %q: %s", host, csp)
		}
	}
}

// /signup's form goes to GitHub through a redirect, which form-action
// covers, so the policy must name GitHub there and nowhere else.
func TestCSPFormActionAllowsGitHubOnly(t *testing.T) {
	t.Parallel()
	w := serveWithSecurityHeaders(t, "/signup", false)
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' https://github.com;") {
		t.Errorf("form-action does not allow exactly self and GitHub: %s", csp)
	}
}

// A handler that needs a different CSP (the raw-blob SVG sandbox) must win
// over the middleware's policy, and building it from the header the
// middleware set keeps the global frame-ancestors directive.
func TestHandlerCSPOverrideWins(t *testing.T) {
	t.Parallel()
	var sandbox string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sandbox = svgResponseCSP(w.Header().Get("Content-Security-Policy"))
		w.Header().Set("Content-Security-Policy", sandbox)
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/alice/site/raw/main/README.md", nil)
	w := httptest.NewRecorder()
	cspnonce.Middleware(securityHeadersWith(nil)(inner)).ServeHTTP(w, req)
	if got := w.Header().Get("Content-Security-Policy"); got != sandbox {
		t.Errorf("CSP = %q, want the handler's sandbox policy", got)
	}
	for _, want := range []string{"frame-ancestors 'none'", "sandbox"} {
		if !strings.Contains(sandbox, want) {
			t.Errorf("sandbox CSP missing %q: %s", want, sandbox)
		}
	}
}

// Every response defaults to a private policy so a CDN never stores it; a
// handler that sets its own policy (public static assets) replaces it.
func TestPrivateCacheDefault(t *testing.T) {
	t.Parallel()
	serve := func(h http.HandlerFunc) string {
		w := httptest.NewRecorder()
		privateCacheDefault(h).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/alice/site/blob/main/logo.svg", nil))
		return w.Header().Get("Cache-Control")
	}
	if got := serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }); got != cachePrivate {
		t.Errorf("default Cache-Control = %q, want %q", got, cachePrivate)
	}
	override := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusOK)
	}
	if got := serve(override); got != "public, max-age=60" {
		t.Errorf("override Cache-Control = %q, want the handler's public policy", got)
	}
}

// A response a shared cache may store never carries Set-Cookie, however
// the handler writes it: a CDN that kept the cookie would hand one
// visitor's session to the next. A private response keeps its cookie.
func TestNoCookieOnSharedCacheableResponse(t *testing.T) {
	t.Parallel()
	cookie := func(w http.ResponseWriter) {
		http.SetCookie(w, &http.Cookie{Name: "gitstack_session", Value: "s3cret"})
	}
	for _, tc := range []struct {
		name  string
		h     http.HandlerFunc
		keeps bool
	}{
		{"private default", func(w http.ResponseWriter, r *http.Request) {
			cookie(w)
			w.WriteHeader(http.StatusOK)
		}, true},
		{"public via WriteHeader", func(w http.ResponseWriter, r *http.Request) {
			cookie(w)
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.WriteHeader(http.StatusOK)
		}, false},
		{"public via Write", func(w http.ResponseWriter, r *http.Request) {
			cookie(w)
			w.Header().Set("Cache-Control", "Public, max-age=300")
			_, _ = w.Write([]byte("x"))
		}, false},
		{"public via Flush", func(w http.ResponseWriter, r *http.Request) {
			cookie(w)
			w.Header().Set("Cache-Control", "max-age=60, public")
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush through the wrapper: %v", err)
			}
		}, false},
		{"s-maxage", func(w http.ResponseWriter, r *http.Request) {
			cookie(w)
			w.Header().Set("Cache-Control", "s-maxage=60")
			w.WriteHeader(http.StatusOK)
		}, false},
		{"cookie set after public", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=3600")
			cookie(w)
			w.WriteHeader(http.StatusNotModified)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			privateCacheDefault(tc.h).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
			got := w.Result().Header.Values("Set-Cookie")
			if tc.keeps && len(got) != 1 {
				t.Errorf("private response lost its cookie: %q", got)
			}
			if !tc.keeps && len(got) != 0 {
				t.Errorf("Cache-Control %q carried Set-Cookie %q", w.Result().Header.Get("Cache-Control"), got)
			}
		})
	}
}
