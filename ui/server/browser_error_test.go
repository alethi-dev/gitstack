package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/requestid"
)

// serveBrowserError renders writeBrowserError behind the request-ID
// middleware, as the HTTP server's browserErrors reaches it.
func serveBrowserError(t *testing.T, req *http.Request, status int, code string) *httptest.ResponseRecorder {
	t.Helper()
	s := &Server{}
	h := requestid.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.writeBrowserError(w, r, status, code)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("status = %d, want %d", w.Code, status)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	body := w.Body.String()
	if strings.Contains(body, `{"error"`) {
		t.Fatalf("page carries the JSON envelope: %s", body)
	}
	if strings.Contains(body, "—") {
		t.Fatal("page contains an em dash")
	}
	return w
}

func TestBrowserErrorCSRFPage(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/alice/create/github", nil)
	req.Host = "gitstack.test"
	req.Header.Set("Referer", "https://gitstack.test/dashboard?tab=repos")
	body := serveBrowserError(t, req, http.StatusForbidden, "csrf_invalid").Body.String()
	for _, want := range []string{
		"HTTP 403 · forbidden",
		"This form has expired",
		"Go back, reload the page, and send it again.",
		`href="/dashboard?tab=repos"`,
		`data-request-error="403"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "CSRF token missing") {
		t.Error("page shows the envelope's message")
	}
}

func TestBrowserErrorBackURLStaysOnSite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, referer, want string
		method, path        string
	}{
		{"same site", "https://gitstack.test/alice?x=1", "/alice?x=1", http.MethodPost, "/alice/create/github"},
		{"other site", "https://evil.test/phish", "/", http.MethodPost, "/alice/create/github"},
		{"none", "", "/", http.MethodGet, "/github/app/user/callback"},
		{"protocol relative path", "https://gitstack.test//evil.test", "/", http.MethodPost, "/x"},
		{"the failing page itself", "https://gitstack.test/auth/github/callback", "/", http.MethodGet, "/auth/github/callback"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Host = "gitstack.test"
			if c.referer != "" {
				req.Header.Set("Referer", c.referer)
			}
			if got := browserErrorBackURL(req, false); got != c.want {
				t.Fatalf("back = %q, want %q", got, c.want)
			}
		})
	}
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if got := browserErrorBackURL(req, true); got != "/dashboard" {
		t.Fatalf("signed-in fallback = %q, want /dashboard", got)
	}
}

func TestBrowserErrorUnauthorizedOffersSignIn(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/github/install/start", nil)
	body := serveBrowserError(t, req, http.StatusUnauthorized, "unauthorized").Body.String()
	for _, want := range []string{"Sign in to continue", `href="/login`, ">Sign in<"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// Sign in returns to the page that asked for it on a page load, and to the
// page a refused post came from (a post cannot be replayed).
func TestBrowserErrorSignInNext(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/github/install/start?next=%2Falice", nil)
	req.Host = "gitstack.test"
	req.Header.Set("Referer", "https://gitstack.test/alice")
	body := serveBrowserError(t, req, http.StatusUnauthorized, "unauthorized").Body.String()
	if want := `href="/login?next=%2Fgithub%2Finstall%2Fstart%3Fnext%3D%252Falice"`; !strings.Contains(body, want) {
		t.Errorf("GET sign-in link: want %s in\n%s", want, body)
	}
	req = httptest.NewRequest(http.MethodPost, "/alice/-/create", nil)
	req.Host = "gitstack.test"
	req.Header.Set("Referer", "https://gitstack.test/alice")
	body = serveBrowserError(t, req, http.StatusUnauthorized, "unauthorized").Body.String()
	if want := `href="/login?next=%2Falice"`; !strings.Contains(body, want) {
		t.Errorf("POST sign-in link: want %s in\n%s", want, body)
	}
}

func TestBrowserErrorOAuthStatePage(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/auth/github/callback?state=x", nil)
	body := serveBrowserError(t, req, http.StatusBadRequest, "oauth_state_invalid").Body.String()
	if !strings.Contains(body, "This sign-in link has expired") {
		t.Errorf("page missing the expired-link heading: %s", body)
	}
}

func TestBrowserErrorServerFaultUsesServerErrorPage(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/github/app/user/callback", nil)
	w := serveBrowserError(t, req, http.StatusServiceUnavailable, "review_storage_unavailable")
	body := w.Body.String()
	for _, want := range []string{"HTTP 503 · server error", "Something went wrong on our side", ">" + w.Header().Get(requestid.Header) + "<"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestBrowserErrorGitHubUnconfigured(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/github/app/user/start", nil)
	body := serveBrowserError(t, req, http.StatusServiceUnavailable, "github_app_disabled").Body.String()
	if !strings.Contains(body, "GitHub is not set up on this server") {
		t.Errorf("page missing the unconfigured heading: %s", body)
	}
}

func TestBrowserErrorNotFound(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/repos/alice/missing", nil)
	body := serveBrowserError(t, req, http.StatusNotFound, "not_found").Body.String()
	if !strings.Contains(body, "This page is not in the stack") {
		t.Errorf("404 is not the not-found page: %s", body)
	}
}
