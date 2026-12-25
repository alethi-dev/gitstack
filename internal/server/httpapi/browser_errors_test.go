package httpapi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// browserAccept is what a browser sends on a page load.
const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

// pageRecorder is a stand-in for the UI's error page that records what it
// was asked to render.
type pageRecorder struct {
	called bool
	status int
	code   string
}

func (p *pageRecorder) page(w http.ResponseWriter, _ *http.Request, status int, code string) {
	p.called, p.status, p.code = true, status, code
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html><title>error page</title><p>%d %s</p>", status, code)
}

func TestBrowserNavigation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		headers map[string]string
		path    string
		want    bool
	}{
		{"navigate", map[string]string{"Sec-Fetch-Mode": "navigate", "Accept": browserAccept}, "/x", true},
		{"navigate any accept", map[string]string{"Sec-Fetch-Mode": "navigate", "Accept": "*/*"}, "/x", true},
		{"no fetch metadata, browser accept", map[string]string{"Accept": browserAccept}, "/x", true},
		{"htmx", map[string]string{"HX-Request": "true", "Sec-Fetch-Mode": "cors", "Accept": "text/html, */*"}, "/x", false},
		{"htmx even when navigate", map[string]string{"HX-Request": "true", "Sec-Fetch-Mode": "navigate"}, "/x", false},
		{"page fetch asking for html", map[string]string{"Sec-Fetch-Mode": "cors", "Accept": "text/html"}, "/x", false},
		{"page fetch same-origin", map[string]string{"Sec-Fetch-Mode": "same-origin", "Accept": "application/json"}, "/x", false},
		{"gs and API clients", map[string]string{"Authorization": "Bearer tok"}, "/api/v1/repos", false},
		{"bearer with html accept", map[string]string{"Authorization": "Bearer tok", "Accept": browserAccept}, "/api/v1/repos", false},
		{"git client", map[string]string{"Accept": "*/*"}, "/a/b.git/info/refs", false},
		{"git route with html accept", map[string]string{"Accept": browserAccept}, "/a/b.git/info/refs", false},
		{"no accept", nil, "/x", false},
		{"wildcard only", map[string]string{"Accept": "*/*"}, "/x", false},
		{"json first", map[string]string{"Accept": "application/json, text/html;q=0.5"}, "/x", false},
		{"json and html equal", map[string]string{"Accept": "application/json, text/html"}, "/x", false},
		{"html over json", map[string]string{"Accept": "text/html, application/json;q=0.9"}, "/x", true},
		{"html refused", map[string]string{"Accept": "text/html;q=0"}, "/x", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, c.path, nil)
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			if got := browserNavigation(r); got != c.want {
				t.Fatalf("browserNavigation = %v, want %v", got, c.want)
			}
		})
	}
}

func TestBrowserErrorsSwapsJSONErrorForPage(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	p := &pageRecorder{}
	srv.WithBrowserErrorPage(p.page)
	h := srv.browserErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		w.Header().Set("WWW-Authenticate", `Basic realm="gitstack"`)
		writeErr(w, http.StatusBadRequest, "oauth_state_invalid", "secret detail /data/repos")
	}))
	r := httptest.NewRequest(http.MethodGet, "/api/v1/github/callback", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Accept", browserAccept)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if !p.called || p.status != http.StatusBadRequest || p.code != "oauth_state_invalid" {
		t.Fatalf("page = %+v, want called with 400 oauth_state_invalid", p)
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	body := w.Body.String()
	if strings.Contains(body, `"error"`) || strings.Contains(body, "secret detail") {
		t.Fatalf("JSON envelope reached the browser: %s", body)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self' 'nonce-") {
		t.Fatalf("CSP = %q, want the page policy", csp)
	}
	if got := w.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("WWW-Authenticate = %q, want none on the page", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestBrowserErrorsLeavesOtherResponsesAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		headers map[string]string
		handler http.HandlerFunc
		status  int
		body    string
	}{
		{
			name:    "htmx keeps JSON",
			headers: map[string]string{"HX-Request": "true", "Accept": browserAccept},
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeErr(w, 403, "csrf_invalid", "CSRF token missing or invalid")
			},
			status: 403, body: `{"error":{"code":"csrf_invalid","message":"CSRF token missing or invalid"}}`,
		},
		{
			name:    "API client keeps JSON",
			headers: map[string]string{"Authorization": "Bearer tok"},
			handler: func(w http.ResponseWriter, _ *http.Request) { writeErr(w, 409, "already_exists", "alice/site") },
			status:  409, body: `{"error":{"code":"already_exists","message":"alice/site"}}`,
		},
		{
			name:    "page fetch keeps JSON",
			headers: map[string]string{"Sec-Fetch-Mode": "cors", "Accept": "application/json"},
			handler: func(w http.ResponseWriter, _ *http.Request) { writeErr(w, 400, "bad_request", "invalid JSON") },
			status:  400, body: `{"error":{"code":"bad_request","message":"invalid JSON"}}`,
		},
		{
			name:    "navigation success JSON passes",
			headers: map[string]string{"Sec-Fetch-Mode": "navigate"},
			handler: func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"ok": "yes"}) },
			status:  200, body: `{"ok":"yes"}`,
		},
		{
			name:    "navigation HTML error passes",
			headers: map[string]string{"Sec-Fetch-Mode": "navigate"},
			handler: func(w http.ResponseWriter, r *http.Request) { http.Error(w, "plain refusal", http.StatusForbidden) },
			status:  403, body: "plain refusal",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := newTestServerWithSeed(t)
			p := &pageRecorder{}
			srv.WithBrowserErrorPage(p.page)
			r := httptest.NewRequest(http.MethodPost, "/x", nil)
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			srv.browserErrors(c.handler).ServeHTTP(w, r)
			if p.called {
				t.Fatalf("page rendered for %s", c.name)
			}
			if w.Code != c.status || strings.TrimSpace(w.Body.String()) != c.body {
				t.Fatalf("got %d %q, want %d %q", w.Code, w.Body.String(), c.status, c.body)
			}
		})
	}
}

// TestBrowserErrorsCSRFRefusal drives the whole middleware chain: a
// signed-in browser's native form post with no CSRF header (what the
// GitHub create card's retry used to send) gets the HTML page, while the
// same refusal to htmx stays the JSON envelope.
func TestBrowserErrorsCSRFRefusal(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	p := &pageRecorder{}
	srv.WithBrowserErrorPage(p.page)
	sid := "sess-browser-errors"
	srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: srv.testUserULID, CSRFToken: "csrf-1", ExpiresAt: time.Now().Add(time.Hour),
	})
	post := func(headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/me/time-zone", strings.NewReader("name=x"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}

	w := post(map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Accept": browserAccept})
	if !p.called || p.status != http.StatusForbidden || p.code != "csrf_invalid" {
		t.Fatalf("native post: page = %+v, want 403 csrf_invalid", p)
	}
	if ct := w.Header().Get("Content-Type"); w.Code != http.StatusForbidden || !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("native post: %d %q, want 403 text/html", w.Code, ct)
	}

	p.called = false
	w = post(map[string]string{"HX-Request": "true", "Sec-Fetch-Mode": "cors", "Accept": "text/html, */*"})
	if p.called {
		t.Fatal("htmx post rendered the page")
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != http.StatusForbidden || env.Error.Code != "csrf_invalid" {
		t.Fatalf("htmx post: %d %s, want the 403 csrf_invalid envelope", w.Code, w.Body.String())
	}

	// A browser that sends no Fetch Metadata is still recognised by its
	// Accept header.
	p.called = false
	w = post(map[string]string{"Accept": browserAccept})
	if !p.called || p.code != "csrf_invalid" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("Accept-only post: page = %+v, %d %q", p, w.Code, w.Header().Get("Content-Type"))
	}

	// An envelope past compressMinSize to a browser that takes gzip: the
	// compressor wraps browserErrors from outside, so the JSON is caught
	// before it is gzipped and the page is what gets compressed.
	big := strings.Repeat("detail ", 300)
	srv.Router().Get("/test-big-error", func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusConflict, "big_refusal", big)
	})
	get := func(headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/test-big-error", nil)
		r.Header.Set("Accept-Encoding", "gzip")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	p.called = false
	w = get(map[string]string{"Sec-Fetch-Mode": "navigate", "Accept": browserAccept})
	if !p.called || p.status != http.StatusConflict || p.code != "big_refusal" {
		t.Fatalf("gzip navigation: page = %+v, want 409 big_refusal", p)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("gzip navigation: Content-Type = %q, want text/html", ct)
	}
	if body := gunzipBody(t, w); strings.Contains(body, big) || !strings.Contains(body, "409 big_refusal") {
		t.Fatalf("gzip navigation body: %s", body)
	}
	// The same envelope to a script is still gzipped JSON.
	p.called = false
	w = get(map[string]string{"Sec-Fetch-Mode": "cors", "Accept": "application/json"})
	if p.called || w.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("gzip fetch: page called %v, %q %q", p.called, w.Header().Get("Content-Encoding"), w.Header().Get("Content-Type"))
	}
	if body := gunzipBody(t, w); !strings.Contains(body, `"code":"big_refusal"`) {
		t.Fatalf("gzip fetch body: %s", body)
	}
}

// gunzipBody is w's body, decompressed when it was gzipped.
func gunzipBody(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Header().Get("Content-Encoding") != "gzip" {
		return w.Body.String()
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return string(b)
}

// TestBrowserErrorsServerFaultIsThe500Page runs the UI's own page behind
// the whole chain: a 5xx JSON envelope to a browser page load ends on the
// styled 500 page, with its reference and none of the error's text.
func TestBrowserErrorsServerFaultIsThe500Page(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(nil)
	ds := devices.NewPostgresStore(sqlDB)
	bus := events.New()
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t)}
	srv, err := New(cfg, "", us, rps, sess, ds, bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: us, Repos: rps, RepoRoot: cfg.RepoRoot, Sessions: sess, Bus: bus, Devices: ds,
		Feedback:                feedback.NewPostgresStore(sqlDB),
		InstallServerErrorPage:  srv.WithServerErrorPage,
		InstallBrowserErrorPage: srv.WithBrowserErrorPage,
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	srv.Router().Get("/test-fault", func(w http.ResponseWriter, req *http.Request) {
		writeInternalErr(req.Context(), w, "git_init", errors.New("git init --bare /data/repos/x: exit status 128"))
	})
	r := httptest.NewRequest(http.MethodGet, "/test-fault", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Accept", browserAccept)
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("fault: %d %q, want a 500 HTML page", w.Code, w.Header().Get("Content-Type"))
	}
	body := gunzipBody(t, w)
	for _, want := range []string{"HTTP 500 · server error", "Something went wrong on our side", ">" + w.Header().Get(requestid.Header) + "<"} {
		if !strings.Contains(body, want) {
			t.Errorf("500 page missing %q", want)
		}
	}
	if strings.Contains(body, "/data/repos") || strings.Contains(body, `"error"`) {
		t.Errorf("500 page leaked the envelope or its cause:\n%s", body)
	}
}
