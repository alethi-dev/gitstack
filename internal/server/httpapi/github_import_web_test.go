package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// The dashboard's "Import from GitHub" form (POST /{ns}/import/github) and
// gs repo import (POST /api/v1/repos/import/github) are one import. These
// tests drive the WEB form through the production wiring and pin that it
// meets every storage guard the JSON API does: the form used to carry its
// own copy of the import that checked only the repo count, so a Free
// namespace could import an arbitrarily large repository from the browser.

// webForms posts an SSR form to path as the user mountWebForms logged in.
type webForms func(path string, form url.Values) (int, string)

// importRepo submits the dashboard's import form on ns's page.
func (post webForms) importRepo(ns, repo string) (int, string) {
	return post("/"+ns+"/import/github", url.Values{"github_repo": {repo}})
}

// mountWebForms registers the SSR routes on srv's router, wired the way
// nodes/httpapi wires production, and returns a poster that submits forms
// as handle (which must already be a user on srv).
func mountWebForms(t *testing.T, srv *Server, ts *httptest.Server, handle string) webForms {
	t.Helper()
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: srv.users, Repos: srv.repos, RepoRoot: srv.cfg.RepoRoot,
		Sessions: srv.sessions, Devices: srv.devices, Bus: srv.bus,
		Feedback:          feedback.NewPostgresStore(dbtest.Open(t)),
		OrgNamespaces:     srv.orgNamespaces,
		OrgMembers:        srv.orgMembers,
		GitHubAppEnabled:  true,
		GitHubAppMode:     srv.cfg.GitHubApp.Mode,
		GitHubAppProvider: srv.ghAppProvider,
		SeatQuotaExceeded: srv.SeatQuotaExceededFunc(),
		ImportGitHubRepo:  srv.ImportGitHubRepo,
		CreateGitHubRepo:  srv.CreateGitHubRepo,
	}); err != nil {
		t.Fatal(err)
	}
	u, ok := srv.users.ByHandle(context.Background(), handle)
	if !ok {
		t.Fatalf("no user %q", handle)
	}
	sid := "sess-web-forms-" + handle
	srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: u.ULID, CSRFToken: "csrf-web-forms", ExpiresAt: time.Now().Add(time.Hour),
	})
	return func(path string, form url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.Header.Set("X-CSRF-Token", "csrf-web-forms")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
}

// holdCreateImportPool shrinks srv's create/import pool to one slot with no
// queue and holds that slot until the test ends, as if a slow import were
// running.
func holdCreateImportPool(t *testing.T, srv *Server) {
	t.Helper()
	srv.createImportGov = newGitGovernor(gitLimits{
		MaxProcesses: 1, MaxPerRepo: 1, MaxPerPrincipal: 1, MaxQueued: 0, QueueWait: 0,
	})
	release, err := srv.createImportGov.acquire(context.Background(), "other/slow", "user:someone")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
}

// localImportServer is a plan-free server with the local GitHub provider at
// upstreamRoot, wrapped by wrap when non-nil.
func localImportServer(t *testing.T, upstreamRoot string, wrap func(githubapp.Provider) githubapp.Provider) (*Server, *httptest.Server) {
	t.Helper()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	srv.cfg.GitHubApp.Mode = "local"
	var provider githubapp.Provider
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: upstreamRoot})
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		provider = wrap(provider)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	return srv, ts
}

// unreportedSizeProvider is the local provider with GitHub's reported size
// hidden, the way GitHub reports a tiny or freshly pushed repo as 0 KiB. It
// forces the import past the pre-clone size checks so the clone-time cap is
// the one that has to catch it.
type unreportedSizeProvider struct{ githubapp.Provider }

func (p unreportedSizeProvider) FindRepo(ctx context.Context, ids []int64, owner, name string) (githubapp.RepoInfo, error) {
	info, err := p.Provider.FindRepo(ctx, ids, owner, name)
	info.SizeKB = 0
	return info, err
}

// assertNotImported fails when the refused import left a registry row, the
// destination repo, or a temp clone behind.
func assertNotImported(t *testing.T, srv *Server, ns, name string) {
	t.Helper()
	if _, ok := srv.repos.Get(context.Background(), ns, name); ok {
		t.Errorf("refused web import still registered %s/%s", ns, name)
	}
	entries, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".import-") {
			t.Errorf("refused web import left temp clone %s behind", e.Name())
		}
	}
}

func TestWebGitHubImportRefusedOverReportedSize(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedOversizedUpstream(t, filepath.Join(upstreamRoot, "alice", "upstream.git"))
	srv, ts := localImportServer(t, upstreamRoot, nil)
	srv.cfg.Limits.MaxRepoBytes = 1 << 10 // 1 KiB
	web := mountWebForms(t, srv, ts, "alice")

	entriesBefore, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	code, body := web.importRepo("alice", "alice/upstream")
	if code != http.StatusOK {
		t.Fatalf("status = %d; the form answers refusals in the card. body=%s", code, body)
	}
	if !strings.Contains(body, "GitHub reports this repository as") || !strings.Contains(body, "repository size limit") {
		t.Errorf("card does not explain the size refusal:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "upstream")
	entriesAfter, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Errorf("repo root entries changed from %d to %d; a refused-before-clone import must touch nothing on disk",
			len(entriesBefore), len(entriesAfter))
	}
}

// GitHub can under-report a repository (or report 0), so the clone itself
// runs under the cap and is killed and cleaned up when it passes it.
func TestWebGitHubImportRefusedOverCapAtClone(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedOversizedUpstream(t, filepath.Join(upstreamRoot, "alice", "upstream.git"))
	srv, ts := localImportServer(t, upstreamRoot, func(p githubapp.Provider) githubapp.Provider {
		return unreportedSizeProvider{p}
	})
	srv.cfg.Limits.MaxRepoBytes = 1 << 10
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("alice", "alice/upstream")
	if !strings.Contains(body, "on disk") || !strings.Contains(body, "repository size limit") {
		t.Errorf("card does not explain the clone-time size refusal:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "upstream")
}

func TestWebGitHubImportRefusedOverPerRepoPlanCap(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.GitHubApp.Mode = "local"
	seedSparseUpstream(t, upstreamRoot, "alice", "huge", 2<<30) // over free's 500 MiB
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("alice", "alice/huge")
	if !strings.Contains(body, "per-repository storage limit") || !strings.Contains(body, "dev@alethi.dev") {
		t.Errorf("card does not name the plan cap and its remedy:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "huge")
}

func TestWebGitHubImportRefusedOverNamespacePool(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.GitHubApp.Mode = "local"
	// 800 MiB already held, then a 400 MiB import: inside the per-repo cap,
	// over the 1 GiB pool.
	if err := repotest.Create(srv.cfg.RepoRoot, "alice", "existing"); err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "existing"),
		Namespace: "alice", Name: "existing", OwnerULID: "u", CreatedAt: "t",
		Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	seedSparseBytes(t, registeredBare(t, srv, "alice", "existing"), 800<<20)
	noteStorageWrite(t, srv, "alice", "existing")
	seedSparseUpstream(t, upstreamRoot, "alice", "modest", 400<<20)
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("alice", "alice/modest")
	if !strings.Contains(body, "plan storage quota") {
		t.Errorf("card does not name the storage pool:\n%s", body)
	}
	if strings.Contains(body, "per-repository") {
		t.Errorf("card blames the per-repo cap for a pool overage:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "modest")
}

func TestWebGitHubImportRefusedWhenLowDisk(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedSparseUpstream(t, upstreamRoot, "alice", "small", 1<<10)
	srv, ts := localImportServer(t, upstreamRoot, nil)
	forceLowDisk(t, srv)
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("alice", "alice/small")
	if !strings.Contains(body, "low on free space") {
		t.Errorf("card does not explain the low-disk refusal:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "small")
}

// The clone runs inside the bounded create/import pool: with the pool
// full, the form is turned away before anything is cloned.
func TestWebGitHubImportRefusedWhenPoolFull(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedSparseUpstream(t, upstreamRoot, "alice", "small", 1<<10)
	srv, ts := localImportServer(t, upstreamRoot, nil)
	holdCreateImportPool(t, srv)
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("alice", "alice/small")
	if !strings.Contains(body, "Too many repository creates or imports") {
		t.Errorf("card does not explain the overload:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "small")
}

// The repo-count cap, through the real plan gate rather than a stubbed
// predicate. Free allows a handful of repos; seed past it.
func TestWebGitHubImportRefusedAtRepoCap(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.GitHubApp.Mode = "local"
	for i := 0; i <= plans.For(plans.TierFree).MaxRepos; i++ {
		name := "r" + strconv.Itoa(i)
		if err := srv.repos.Create(context.Background(), registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: "u",
			CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedSparseUpstream(t, upstreamRoot, "alice", "small", 1<<10)
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("alice", "alice/small")
	if !strings.Contains(body, "fair-use repository limit") {
		t.Errorf("card does not explain the repo cap:\n%s", body)
	}
	assertNotImported(t, srv, "alice", "small")
}

// From an org's page the form imports into that org, and the org's own plan
// governs: here its repo cap.
func TestWebGitHubImportIntoOrgRefusedAtRepoCap(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.GitHubApp.Mode = "local"
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	if err := srv.orgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: alice.ULID, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.orgMembers.SeedOwner(context.Background(), "acme", alice.ULID, "t"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= plans.For(plans.TierFree).MaxRepos; i++ {
		name := "r" + strconv.Itoa(i)
		if err := srv.repos.Create(context.Background(), registry.Repo{
			ID: repotest.ID("acme", name), Namespace: "acme", Name: name, OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedSparseUpstream(t, upstreamRoot, "acme", "widget", 1<<10)
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.importRepo("acme", "acme/widget")
	if !strings.Contains(body, "fair-use repository limit") {
		t.Errorf("card does not explain the org's repo cap:\n%s", body)
	}
	assertNotImported(t, srv, "acme", "widget")
}

// The same form, unrefused, still imports, kicks the storage rollup, and
// renders the success card.
func TestWebGitHubImportSucceedsUnderEveryGuard(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedSparseUpstream(t, upstreamRoot, "alice", "small", 1<<10)
	srv, ts := localImportServer(t, upstreamRoot, nil)
	srv.cfg.Limits.MaxRepoBytes = 1 << 30
	web := mountWebForms(t, srv, ts, "alice")

	code, body := web.importRepo("alice", "alice/small")
	if code != http.StatusOK {
		t.Fatalf("status = %d. body=%s", code, body)
	}
	rec, ok := srv.repos.Get(context.Background(), "alice", "small")
	if !ok {
		t.Fatalf("web import did not register the repo:\n%s", body)
	}
	if !rec.GitHubLink.MirrorEnabled || rec.GitHubLink.Owner != "alice" {
		t.Errorf("GitHubLink = %+v; want an enabled mirror of alice/small", rec.GitHubLink)
	}
}
