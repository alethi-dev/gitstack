package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// TestWebRepoCreateNeedsCSRF runs the create card's GitStack-only create
// (POST /{ns}/-/create) behind the whole chain, wired as production wires
// it: a signed-in post without the CSRF header is refused, with the JSON
// envelope for htmx and the HTML page for a native post, and creates
// nothing; with the header it creates the repo and sends the browser to it.
func TestWebRepoCreateNeedsCSRF(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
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
		CreateRepo:              srv.CreateRepo,
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	uid, _ := ulid.New()
	if err := us.Add(ctx, users.User{ULID: uid, Handle: "pk", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	sid := "sess-web-create"
	sess.Put(ctx, sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-1", ExpiresAt: time.Now().Add(time.Hour)})
	post := func(name string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/pk/-/create", strings.NewReader(url.Values{"name": {name}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}

	w := post("widget", map[string]string{"HX-Request": "true", "Sec-Fetch-Mode": "cors"})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"code":"csrf_invalid"`) {
		t.Fatalf("htmx post without the header: %d %s", w.Code, w.Body.String())
	}
	w = post("widget", map[string]string{"Sec-Fetch-Mode": "navigate", "Accept": browserAccept})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "This form has expired") {
		t.Fatalf("native post without the header: %d %s", w.Code, w.Body.String())
	}
	if _, ok := rps.Get(ctx, "pk", "widget"); ok {
		t.Fatal("a refused post created the repo")
	}

	w = post("widget", map[string]string{"HX-Request": "true", "Sec-Fetch-Mode": "cors", "X-CSRF-Token": "csrf-1"})
	if w.Code != http.StatusNoContent || w.Header().Get("HX-Redirect") != "/pk/widget" {
		t.Fatalf("post with the header: %d HX-Redirect=%q %s", w.Code, w.Header().Get("HX-Redirect"), w.Body.String())
	}
	if rec, ok := rps.Get(ctx, "pk", "widget"); !ok || rec.OwnerULID != uid {
		t.Fatalf("repo = %+v, %v; want pk/widget owned by pk", rec, ok)
	}
}
