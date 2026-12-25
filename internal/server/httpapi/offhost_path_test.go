package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// A path with an empty first segment never redirects, through the whole
// chain with the UI's routes mounted: the old History URL and a tree's
// branch switch would otherwise answer with a Location starting "//",
// which a browser follows to another host.
func TestOffHostPathsNeverRedirect(t *testing.T) {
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
		Feedback: feedback.NewPostgresStore(sqlDB),
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	for _, path := range []string{
		"//example.com/commits",
		"//example.com/tree/a/?branch=b",
		"/%5Cexample.com/commits",
		"/%2Fexample.com/commits",
		"/%09/example.com/commits",
	} {
		r := httptest.NewRequest(http.MethodGet, "http://gitstack.test"+path, nil)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if loc := w.Header().Get("Location"); loc != "" || w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d Location %q; want a 404 with no redirect", path, w.Code, loc)
		}
	}
	// One slash is an ordinary path.
	r := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("GET /api/v1/health: %d; want 200", w.Code)
	}
}

func TestOffHostPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/":                false,
		"/alice/repo":      false,
		"/alice//repo":     false,
		"//evil.com":       true,
		`/\evil.com`:       true,
		"/\t/evil.com":     true,
		"/\n\\evil.com":    true,
		"/a/b?next=//evil": false,
	} {
		if got := offHostPath(p); got != want {
			t.Errorf("offHostPath(%q) = %v; want %v", p, got, want)
		}
	}
}
