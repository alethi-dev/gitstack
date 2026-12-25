package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui"
)

// serveServerError runs serverError behind the request-ID middleware, the
// way every handler reaches it in the real chain.
func serveServerError(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	s := &Server{}
	h := requestid.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serverError(w, r, "load widgets failed", errors.New("disk on fire"), "repo", "tester/demo")
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	return w
}

func TestServerErrorPageForBrowserLoads(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/tester/demo", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	w := serveServerError(t, req)

	ref := w.Header().Get(requestid.Header)
	body := w.Body.String()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	for _, want := range []string{
		"Something went wrong on our side",
		">" + ref + "<",
		">" + buildinfo.Version + "<",
		`data-copy-text="ref ` + ref + ` · build ` + buildinfo.Version + `"`,
		`<script src="` + ui.AssetURL("server-error.js") + `" defer></script>`,
		`data-server-error-retry`,
		// Signed out: Report this is a plain link, not the in-place dialog.
		`href="/_feedback"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "disk on fire") {
		t.Error("page leaked the internal error text")
	}
	if strings.Contains(body, "—") {
		t.Error("page contains an em-dash")
	}
}

func TestServerErrorTextForHTMX(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/tester/demo/reviews", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept", "text/html")
	w := serveServerError(t, req)

	ref := w.Header().Get(requestid.Header)
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	if got, want := strings.TrimSpace(w.Body.String()), "Something went wrong on our side (ref "+ref+")."; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestServerErrorTextForNonBrowserClients(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/tester/demo/-/pr-comments", nil)
	req.Header.Set("Accept", "application/json")
	w := serveServerError(t, req)

	ref := w.Header().Get(requestid.Header)
	if !strings.Contains(w.Body.String(), "(ref "+ref+")") {
		t.Errorf("body = %q, want the ref", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "<html") {
		t.Error("non-browser client got the HTML page")
	}
}

func TestServerErrorLogsWithRequestID(t *testing.T) {
	var buf bytes.Buffer
	log.Init(log.WithWriter(&buf))
	t.Cleanup(func() { log.Init() })

	w := serveServerError(t, httptest.NewRequest(http.MethodGet, "/x", nil))
	ref := w.Header().Get(requestid.Header)
	line := buf.String()
	for _, want := range []string{`"msg":"load widgets failed"`, `"repo":"tester/demo"`, `"err":"disk on fire"`, `"request_id":"` + ref + `"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log line missing %s: %s", want, line)
		}
	}
}

// Signed in, Report this opens the feedback dialog in place, and the page
// carries the dialog shell it swaps into.
func TestServerErrorPageSignedInOpensFeedbackDialog(t *testing.T) {
	t.Parallel()
	us := users.NewPostgresStore(dbtest.Open(t))
	if err := us.Add(context.Background(), users.User{ULID: "01HZZZZZZZZZZZZZZZZZZZZZZZ", Handle: "dev", CreatedAt: "2026-10-02T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sess := sessions.NewStore(nil)
	sess.Put(context.Background(), "sid", sessions.Session{UserULID: "01HZZZZZZZZZZZZZZZZZZZZZZZ", CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	s := &Server{opts: Options{Users: us, Sessions: sess}}

	req := httptest.NewRequest(http.MethodGet, "/tester/demo", nil)
	req.Header.Set("Accept", "text/html")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sid"})
	w := httptest.NewRecorder()
	requestid.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serverError(w, r, "load widgets failed", errors.New("boom"))
	})).ServeHTTP(w, req)

	body := w.Body.String()
	for _, want := range []string{`hx-get="/_feedback/panel"`, `id="gs-feedback-shell"`} {
		if !strings.Contains(body, want) {
			t.Errorf("signed-in page missing %q", want)
		}
	}
	if strings.Contains(body, `href="/_feedback"`) {
		t.Error("signed-in page still links to /_feedback")
	}
}

// Review data the server cannot reach is a 503 with the retry message, for
// a page load and an htmx request alike.
func TestServerErrorReviewStorageUnavailable(t *testing.T) {
	t.Parallel()
	for _, htmx := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodGet, "/tester/demo/reviews/R1", nil)
		req.Header.Set("Accept", "text/html")
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		w := httptest.NewRecorder()
		(&Server{}).serverError(w, req, "load review failed", fmt.Errorf("load: %w", store.ErrUnavailable))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "Review storage is unavailable") {
			t.Errorf("htmx=%v: %d %q, want 503 with the retry message", htmx, w.Code, w.Body.String())
		}
	}
}
