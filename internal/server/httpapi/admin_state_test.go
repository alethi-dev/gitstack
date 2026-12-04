package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// newAdminStateServer builds a sqlite-backed server with the admin state DB
// wired, seeded with admin "root" + non-admin "bob" and one repo (root/acme)
// owned by root, including a bare git repo on disk so RepoDetail can read it.
func newAdminStateServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := newAdminStateServerRoot(t)
	return ts
}

// newAdminStateServerRoot is newAdminStateServer plus the repo root it was
// built on, for tests that need to place files on the volume behind it.
func newAdminStateServerRoot(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	srv, repoRoot := newAdminStateSrv(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, repoRoot
}

// newAdminStateSrv is the *Server-level form of the fixture, for tests that
// call the admin providers directly rather than through HTTP.
func newAdminStateSrv(t *testing.T) (*Server, string) {
	t.Helper()
	repoRoot := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)

	admin := adminUser()
	bob := bobUser()
	us := users.NewSQLiteStore(sqlDB)
	for _, u := range []users.User{admin, bob} {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}

	rps := registry.NewSQLiteStore(sqlDB)
	if err := rps.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("acme", "api"),
		Namespace: "acme", Name: "api", OwnerULID: admin.ULID,
		CreatedAt: "2026-06-10T00:00:00Z", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("Create repo: %v", err)
	}
	bare := repotest.Path(repoRoot, "acme", "api")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}

	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: repoRoot}
	sess := sessions.NewStore(nil)
	srv, err := New(cfg, "test-token", us, rps, sess, seedDevicesForUsers(t, []users.User{admin, bob}, sqlDB), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithAdminDB(sqlDB)
	srv.WithInvites(invites.NewService(sqlDB))
	return srv, repoRoot
}

// adminStatePaths are the read-only admin state endpoints.
var adminStatePaths = []string{
	"/api/v1/admin/status",
	"/api/v1/admin/repos",
	"/api/v1/admin/repos/acme/api",
	"/api/v1/admin/users",
	"/api/v1/admin/users/root",
	"/api/v1/admin/users/root/invites",
	"/api/v1/admin/invites/tree",
	"/api/v1/admin/audit",
	"/api/v1/admin/review-audit",
	"/api/v1/admin/repos/acme/api/review-audit",
}

// TestAdminStatePathsServeAdmins: every read-only operator path answers an
// admin. The refusal side (anonymous, non-admin) is
// TestAdminRoutesRefuseNonAdmins, which walks every admin route.
func TestAdminStatePathsServeAdmins(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	for _, p := range adminStatePaths {
		res := doAuthGET(t, ts, p, adminToken)
		if res.StatusCode != http.StatusOK {
			t.Errorf("admin GET %s = %d; want 200", p, res.StatusCode)
		}
		res.Body.Close()
	}
}

func TestAdminStatusPayload(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/status", adminToken)
	body := readJSON(t, res)
	if body["version"] == nil {
		t.Errorf("status missing version: %v", body)
	}
	if got, _ := body["repos"].(float64); got != 1 {
		t.Errorf("status repos = %v; want 1", body["repos"])
	}
	if got, _ := body["users"].(float64); got != 2 {
		t.Errorf("status users = %v; want 2", body["users"])
	}
}

func TestAdminStatusIncludesDiskAndRuntime(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/status", adminToken)
	body := readJSON(t, res)

	// Data-volume gauges (the collection half of the disk-observability work).
	if got, _ := body["disk_total_bytes"].(float64); got <= 0 {
		t.Errorf("disk_total_bytes = %v; want > 0", body["disk_total_bytes"])
	}
	if got, _ := body["disk_free_bytes"].(float64); got <= 0 {
		t.Errorf("disk_free_bytes = %v; want > 0", body["disk_free_bytes"])
	}
	if _, ok := body["disk_used_pct"]; !ok {
		t.Errorf("status missing disk_used_pct: %v", body)
	}
	// Runtime + queue-depth gauges.
	if got, _ := body["goroutines"].(float64); got <= 0 {
		t.Errorf("goroutines = %v; want > 0", body["goroutines"])
	}
	if _, ok := body["webhook_queue_depth"]; !ok {
		t.Errorf("status missing webhook_queue_depth: %v", body)
	}
	if _, ok := body["mirror_queue_depth"]; !ok {
		t.Errorf("status missing mirror_queue_depth: %v", body)
	}
	// Existing keys still present (backward compatible with gsadmin).
	if body["version"] == nil || body["db_size_bytes"] == nil {
		t.Errorf("status dropped a legacy field: %v", body)
	}
}

// TestAdminStatusIncludesReconcileAndQuota asserts the reconcile-backstop timing
// and GitHub-quota fields (#200) are surfaced. No cycle has run in this fixture,
// so the counters are zero and the budget is unknown (-1).
func TestAdminStatusIncludesReconcileAndQuota(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/status", adminToken)
	body := readJSON(t, res)

	for _, k := range []string{
		"reconcile_last_run_unix", "reconcile_last_duration_ms",
		"reconcile_repos_due", "reconcile_repos_synced", "reconcile_repos_skipped",
		"reconcile_errors", "reconcile_deferred",
		"github_rate_remaining", "github_rate_limit", "github_rate_reset_unix",
	} {
		if _, ok := body[k]; !ok {
			t.Errorf("status missing %q: %v", k, body)
		}
	}
	// No reconcile cycle has run: last-run is 0 (not the epoch-negative zero).
	if got, _ := body["reconcile_last_run_unix"].(float64); got != 0 {
		t.Errorf("reconcile_last_run_unix = %v; want 0 before any cycle", body["reconcile_last_run_unix"])
	}
	// No GitHub provider wired in this fixture: budget must read unknown (-1).
	if got, _ := body["github_rate_remaining"].(float64); got != -1 {
		t.Errorf("github_rate_remaining = %v; want -1 (unknown)", body["github_rate_remaining"])
	}
	if got, _ := body["reconcile_deferred"].(float64); got != 0 {
		t.Errorf("reconcile_deferred = %v; want 0 before any cycle", body["reconcile_deferred"])
	}
}

func TestAdminReposPayload(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/repos", adminToken)
	body := readJSON(t, res)
	repos, _ := body["repos"].([]any)
	if len(repos) != 1 {
		t.Fatalf("repos = %v; want 1", body["repos"])
	}
	r0, _ := repos[0].(map[string]any)
	if r0["owner"] != "root" {
		t.Errorf("owner = %v; want root", r0["owner"])
	}
}

func TestAdminRepoDetailNotFound(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/repos/acme/missing", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("missing repo = %d; want 404", res.StatusCode)
	}
}

func TestAdminUserDetailNotFound(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/users/nobody", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("missing user = %d; want 404", res.StatusCode)
	}
}
