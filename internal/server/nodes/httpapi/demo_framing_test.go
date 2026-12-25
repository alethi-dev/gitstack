package httpapinode_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	httpapinode "github.com/alethi-dev/gitstack/internal/server/nodes/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// TestDemoFraming_OnlyReadOnlyPages: over the production router (global
// CSP included), the homepage may frame the demo repo's read-only pages,
// the ones its live demo walks through, and nothing else of the demo: its
// settings, history, namespace page and admin view keep frame-ancestors
// 'none', as does the same page of any other repo.
func TestDemoFraming_OnlyReadOnlyPages(t *testing.T) {
	httpapinode.OnCore(t)
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	root := t.TempDir()
	git := local.New(root)
	if err := demoseed.Seed(context.Background(), demoseed.Deps{Users: us, Repos: rps, Git: git, Reviews: git}); err != nil {
		t.Fatalf("demoseed.Seed: %v", err)
	}
	sess := sessions.NewStore(nil)
	bus := events.New()
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: root}
	ds := devices.NewPostgresStore(sqlDB)
	srv, err := httpapi.New(cfg, "", us, rps, sess, ds, bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: us, Repos: rps, RepoRoot: root, Sessions: sess, Bus: bus, Devices: ds,
		Feedback: feedback.NewPostgresStore(sqlDB),
	}); err != nil {
		t.Fatalf("uiserver.RegisterRoutes: %v", err)
	}
	h := srv.Handler()
	csp := func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Header().Get("Content-Security-Policy")
	}

	for _, path := range []string{
		"/demo/acme-pay",
		"/demo/acme-pay/tree/add-auth/auth",
		"/demo/acme-pay/blob/add-auth/auth/hash.go",
		"/demo/acme-pay/reviews/R2/1",
	} {
		code, got := csp(path)
		if code != http.StatusOK || !strings.Contains(got, "frame-ancestors 'self'") {
			t.Errorf("%s = %d, CSP %q; want 200 with frame-ancestors 'self'", path, code, got)
		}
	}
	for _, path := range []string{
		"/demo",
		"/demo/acme-pay/settings",
		"/demo/acme-pay/history",
		"/admin/repos/demo/acme-pay",
	} {
		if _, got := csp(path); !strings.Contains(got, "frame-ancestors 'none'") {
			t.Errorf("%s CSP = %q; want frame-ancestors 'none'", path, got)
		}
	}
}
