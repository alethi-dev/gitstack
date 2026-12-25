package httpapinode_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

// TestReservedNamespaceRepoIsUnreachableOnTheWeb: a repo whose namespace
// became one of the server's own top-level routes (auth, hooks, setup, og)
// is not served at its web or git URLs, on the hosted service and on a
// self-host. Some of those paths skip the auth or CSRF middleware
// (/og/* is a public asset, /hooks/<kind>/<id> a webhook), so a repo page
// or git endpoint reached through one would run with no credentials read.
// The fixed routes win; the repo's own pages and git URLs answer 404, and
// only the JSON API, under /api/v1 where every middleware runs, still
// reaches it.
func TestReservedNamespaceRepoIsUnreachableOnTheWeb(t *testing.T) {
	for _, hosted := range []bool{true, false} {
		name := "self-host"
		if hosted {
			name = "hosted"
		}
		t.Run(name, func(t *testing.T) {
			httpapinode.OnCore(t)
			sqlDB := dbtest.Open(t)
			us := users.NewPostgresStore(sqlDB)
			rps := registry.NewPostgresStore(sqlDB)
			root := t.TempDir()
			git := local.New(root)
			if err := demoseed.Seed(context.Background(), demoseed.Deps{Users: us, Repos: rps, Git: git, Reviews: git}); err != nil {
				t.Fatalf("demoseed.Seed: %v", err)
			}
			owner, ok := us.ByHandle(context.Background(), "demo")
			if !ok {
				t.Fatal("no demo user")
			}
			sess := sessions.NewStore(nil)
			sess.Put(context.Background(), "owner-session", sessions.Session{UserULID: owner.ULID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
			bus := events.New()
			cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: root, Hosted: hosted}
			ds := devices.NewPostgresStore(sqlDB)
			srv, err := httpapi.New(cfg, "", us, rps, sess, ds, bus)
			if err != nil {
				t.Fatalf("httpapi.New: %v", err)
			}
			if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
				Hosted: hosted, Users: us, Repos: rps, RepoRoot: root, Sessions: sess, Bus: bus, Devices: ds,
				Feedback: feedback.NewPostgresStore(sqlDB),
			}); err != nil {
				t.Fatalf("uiserver.RegisterRoutes: %v", err)
			}
			h := srv.Handler()
			do := func(method, path string, signedIn bool) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, strings.NewReader(""))
				if signedIn {
					req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "owner-session"})
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w
			}

			ns := "demo"
			for _, reserved := range []string{"auth", "hooks", "setup", "og"} {
				// A repo row is renamed in place; its folder is placed by
				// id, so the repo itself is unchanged.
				if _, err := sqlDB.Exec(`UPDATE repos SET namespace = $1 WHERE namespace = $2`, reserved, ns); err != nil {
					t.Fatal(err)
				}
				ns = reserved
				repo := "/" + ns + "/acme-pay"
				for _, c := range []struct{ method, path string }{
					{http.MethodGet, repo},
					{http.MethodGet, repo + "/history"},
					{http.MethodGet, repo + "/tree/main/auth"},
					{http.MethodGet, repo + ".git/info/refs?service=git-upload-pack"},
					{http.MethodPost, repo + ".git/git-upload-pack"},
					{http.MethodPost, repo + ".git/git-receive-pack"},
				} {
					for _, signedIn := range []bool{false, true} {
						w := do(c.method, c.path, signedIn)
						if w.Code < 400 || w.Code == http.StatusUnauthorized || strings.Contains(w.Header().Get("Content-Type"), "git") {
							t.Errorf("%s %s (signed in: %v) = %d %q; want the repo not served",
								c.method, c.path, signedIn, w.Code, w.Header().Get("Content-Type"))
						}
					}
				}
				// A cookie-authed write without the CSRF header never
				// reaches a repo handler.
				if w := do(http.MethodPost, repo+"/settings/collaborators", true); w.Code < 400 {
					t.Errorf("POST %s/settings/collaborators without CSRF = %d; want refused", repo, w.Code)
				}
				// The JSON API still reaches it, behind every middleware.
				if w := do(http.MethodGet, "/api/v1/repos/"+ns+"/acme-pay", false); w.Code != http.StatusOK {
					t.Errorf("GET /api/v1/repos/%s/acme-pay = %d; want 200: %s", ns, w.Code, w.Body)
				}
			}
		})
	}
}
