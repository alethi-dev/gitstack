package httpapi

import (
	"net/http"
	"os/exec"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestRepoCtxResolves(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, bob},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate}},
	)
	srv.router.With(srv.repoCtx).Get("/__r/{ns}/{name}", func(w http.ResponseWriter, r *http.Request) {
		r2 := ctxRepo(r)
		w.Header().Set("X-Qual", r2.QualifiedName())
		w.WriteHeader(200)
	})

	res := doAuthGET(t, ts, "/__r/alice/site", aliceToken)
	if res.Header.Get("X-Qual") != "alice/site" {
		t.Errorf("qualified = %q (status %d)", res.Header.Get("X-Qual"), res.StatusCode)
	}

	res = doAuthGET(t, ts, "/__r/alice/missing", aliceToken)
	if res.StatusCode != 404 {
		t.Errorf("missing repo: status %d", res.StatusCode)
	}
}

// TestRequirePermBlocksStranger: a stranger on a private repo is answered
// like a missing repo (404, from repoCtx's read gate), never 403, so the
// response does not confirm the repo exists (#254).
func TestRequirePermBlocksStranger(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	eve := eveUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, eve},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate}},
	)
	srv.router.With(srv.repoCtx, srv.requirePerm(authz.PermRead)).
		Get("/__r/{ns}/{name}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })

	res := doAuthGET(t, ts, "/__r/alice/site", eveToken)
	if res.StatusCode != 404 {
		t.Errorf("stranger got %d; want 404 (same as a missing repo)", res.StatusCode)
	}
	res = doAuthGET(t, ts, "/__r/alice/site", aliceToken)
	if res.StatusCode != 204 {
		t.Errorf("owner got %d", res.StatusCode)
	}
}

func TestRequirePermWriteVsRead(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, bob},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate}},
	)
	mustSeedGrants(t, srv, "alice", "site", "readers = [\""+bob.ULID+"\"]\n")
	srv.router.With(srv.repoCtx, srv.requirePerm(authz.PermWrite)).
		Get("/__rw/{ns}/{name}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	res := doAuthGET(t, ts, "/__rw/alice/site", bobToken)
	if res.StatusCode != 403 {
		t.Errorf("read-collab got write = %d", res.StatusCode)
	}
}

// requirePerm reads the repo's grants: an owner grant is admin, a write
// grant is write but not admin.
func TestRequirePermUsesRepoGrants(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	eve := eveUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{alice, bob, eve},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate}},
	)
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "site"); err != nil {
		t.Fatalf("create bare repo: %v", err)
	}
	mustSeedGrants(t, srv, "alice", "site", "owners = [\"bob\"]\nwriters = [\"eve\"]\n")
	srv.router.With(srv.repoCtx, srv.requirePerm(authz.PermAdmin)).
		Get("/__adminrepo/{ns}/{name}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	srv.router.With(srv.repoCtx, srv.requirePerm(authz.PermWrite)).
		Get("/__writerepo/{ns}/{name}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })

	if res := doAuthGET(t, ts, "/__adminrepo/alice/site", bobToken); res.StatusCode != 204 {
		t.Errorf("owner grant admin status = %d; want 204", res.StatusCode)
	}
	if res := doAuthGET(t, ts, "/__adminrepo/alice/site", eveToken); res.StatusCode != 403 {
		t.Errorf("write grant admin status = %d; want 403", res.StatusCode)
	}
	if res := doAuthGET(t, ts, "/__writerepo/alice/site", eveToken); res.StatusCode != 204 {
		t.Errorf("write grant write status = %d; want 204", res.StatusCode)
	}
}

// TestRequirePermAnonymousOnPrivateHTMLRedirectsToLogin asserts the HTML
// branch of deny(): anonymous on a private HTML route gets a 302 to
// /login, not a 403. We mount a synthetic HTML route behind
// repoCtx + requirePerm to exercise this without depending on ui/server.
func TestRequirePermAnonymousOnPrivateHTMLRedirectsToLogin(t *testing.T) {
	t.Parallel()
	owner := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t,
		[]users.User{owner},
		[]registry.Repo{{
			ID:        repotest.ID(owner.Handle, "site"),
			Namespace: owner.Handle, Name: "site", OwnerULID: owner.ULID,
			CreatedAt: "2026-05-29T00:00:00Z", Visibility: registry.VisibilityPrivate,
		}},
	)
	srv.router.Route("/__html/{ns}/{name}", func(r chi.Router) {
		r.Use(srv.repoCtx, srv.requirePerm(authz.PermRead))
		r.Get("/", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Get(ts.URL + "/__html/alice/site/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Errorf("status = %d; want 302", res.StatusCode)
	}
	loc := res.Header.Get("Location")
	if loc == "" || !strings.HasPrefix(loc, "/login?next=") {
		t.Errorf("Location = %q; want /login?next=...", loc)
	}

	// htmx variant: an expired-session boosted request must not receive a
	// 302 (htmx would follow it and swap the login document in with
	// CSP-dead inline scripts); deny() answers 204 + HX-Redirect instead.
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/__html/alice/site/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	hxRes, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer hxRes.Body.Close()
	if hxRes.StatusCode != http.StatusNoContent {
		t.Errorf("HX-Request status = %d; want 204", hxRes.StatusCode)
	}
	hxLoc := hxRes.Header.Get("HX-Redirect")
	if hxLoc == "" || !strings.HasPrefix(hxLoc, "/login?next=") {
		t.Errorf("HX-Redirect = %q; want /login?next=...", hxLoc)
	}
	if l := hxRes.Header.Get("Location"); l != "" {
		t.Errorf("HX-Request response carries Location = %q; want none", l)
	}
}

func TestRequireAdmin(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)
	srv.router.With(srv.requireAdmin).Get("/__admin", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	if res := doAuthGET(t, ts, "/__admin", bobToken); res.StatusCode != 403 {
		t.Errorf("non-admin = %d", res.StatusCode)
	}
	if res := doAuthGET(t, ts, "/__admin", adminToken); res.StatusCode != 204 {
		t.Errorf("admin = %d", res.StatusCode)
	}
}

// TestAdminRoutesRefuseNonAdmins walks the real router and, for every route
// whose middleware chain includes requireAdmin, checks that an anonymous
// caller is refused 401 and a signed-in non-admin 403. The route list comes
// from the router, so a newly added admin route is covered without editing
// this test, and any route under /api/v1/admin/ that is missing the gate
// fails outright.
func TestAdminRoutesRefuseNonAdmins(t *testing.T) {
	t.Parallel()
	admin := adminUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)

	// A method value's code pointer is shared by every receiver, so this
	// names requireAdmin whichever Server it was bound to.
	adminMW := runtime.FuncForPC(reflect.ValueOf(srv.requireAdmin).Pointer()).Name()
	type route struct{ method, path string }
	var routes []route
	err := chi.Walk(srv.router, func(method, pattern string, _ http.Handler, mws ...func(http.Handler) http.Handler) error {
		for _, mw := range mws {
			if runtime.FuncForPC(reflect.ValueOf(mw).Pointer()).Name() == adminMW {
				routes = append(routes, route{method, pattern})
				return nil
			}
		}
		if strings.HasPrefix(pattern, "/api/v1/admin/") {
			t.Errorf("%s %s is under /api/v1/admin/ but not behind requireAdmin", method, pattern)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	// Guard against the walk silently matching nothing (e.g. if chi stops
	// reporting inline middleware): these admin routes must be found.
	found := map[string]bool{}
	for _, r := range routes {
		found[r.method+" "+r.path] = true
	}
	for _, want := range []string{"GET /api/v1/admin/status", "POST /api/v1/users", "PATCH /api/v1/admin/users/{handle}"} {
		if !found[want] {
			t.Fatalf("walk did not find admin route %q; found %d routes: %v", want, len(routes), routes)
		}
	}

	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, r := range routes {
		path := param.ReplaceAllString(r.path, "x")
		t.Run(r.method+" "+r.path, func(t *testing.T) {
			for _, c := range []struct {
				who   string
				token string
				want  int
			}{
				{"anonymous", "", http.StatusUnauthorized},
				{"non-admin", bobToken, http.StatusForbidden},
			} {
				res := doAuthReq(t, ts, r.method, path, "{}", c.token)
				res.Body.Close()
				if res.StatusCode != c.want {
					t.Errorf("%s = %d; want %d", c.who, res.StatusCode, c.want)
				}
			}
		})
	}
}

// seedOwnersFileOnMain commits body as .gitstack/owners.toml on top of main
// (or as main's first commit) and points HEAD at main: what a clone, commit,
// and push to main would leave, written straight into the bare repo.
func seedOwnersFileOnMain(t *testing.T, bare, body string) {
	t.Helper()
	parent := ""
	if newGitCmd(bare, "rev-parse", "--verify", "--quiet", "refs/heads/main").Run() == nil {
		parent = "refs/heads/main"
	}
	gittest.WriteCommits(t, bare, gittest.Commit{
		Ref: "refs/heads/main", Parent: parent, Message: "seed owners", Ident: "Test <test@example.com>",
		Files: map[string]string{".gitstack/owners.toml": body},
	})
	must(t, exec.Command("git", "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/main"))
}
