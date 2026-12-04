package httpapi

import (
	"context"
	"fmt"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// branchSyncTestGitIdentity keeps commit-creating git calls hermetic: CI
// runners have no global git identity, and auto-detection fails on their
// hostnames. Mirrors githubapp/provider_test.go's testGitIdentity.
var branchSyncTestGitIdentity = []string{
	"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
	"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
}

func branchSyncGitCapture(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"--git-dir", bare}, args...)
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = append(cmd.Environ(), branchSyncTestGitIdentity...)
	if strings.Join(args, " ") == "mktree" {
		cmd.Stdin = strings.NewReader("")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", cmdArgs, err, out)
	}
	return string(out)
}

func branchSyncMustGit(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(cmd.Environ(), branchSyncTestGitIdentity...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func branchSyncCommitEmpty(t *testing.T, bare, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(branchSyncGitCapture(t, bare, "mktree"))
	return strings.TrimSpace(branchSyncGitCapture(t, bare, "commit-tree", tree, "-m", msg))
}

func branchSyncCommitOnParent(t *testing.T, bare, parent, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(branchSyncGitCapture(t, bare, "mktree"))
	return strings.TrimSpace(branchSyncGitCapture(t, bare, "commit-tree", tree, "-p", parent, "-m", msg))
}

func branchSyncLocalRef(t *testing.T, bare, branch string) (sha string, exists bool) {
	t.Helper()
	cmdArgs := []string{"--git-dir", bare, "rev-parse", "--verify", "--quiet", "refs/heads/" + branch}
	cmd := exec.Command("git", cmdArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// newBranchSyncFixture builds a local mirror bare repo ("gs") and a fake
// GitHub remote bare repo ("gh") that share a base commit on main, plus a
// second branch ("feature") that exists ONLY on the GitHub remote —
// reproducing gitstack#152: a branch pushed to GitHub with no PR opened
// against it. It returns a *Server wired (cfg + ghAppProvider) so
// s.pullBranch / the reconcile poll can run against it, plus the repo
// record, the two bare paths, and the feature branch's GitHub-side SHA.
func newBranchSyncFixture(t *testing.T) (s *Server, rec registry.Repo, gsBare, ghBare, featureSHA string) {
	t.Helper()
	gsRoot := repocachetest.Root(t)
	ghRoot := filepath.Join(t.TempDir(), "gh-root")

	// gs bare: the local mirror. It already has main (as import + the webhook
	// push fast path keep it current) but has never fetched "feature". Create
	// the shared base commit here first, then push it to the fake GitHub
	// remote so both sides actually have the object.
	gsBare = repotest.Path(gsRoot, "acme", "widgets")
	branchSyncMustGit(t, "init", "--bare", "--initial-branch=main", gsBare)
	base := branchSyncCommitEmpty(t, gsBare, "base")
	branchSyncGitCapture(t, gsBare, "update-ref", "refs/heads/main", base)

	ghBare = filepath.Join(ghRoot, "acme", "widgets.git")
	branchSyncMustGit(t, "init", "--bare", "--initial-branch=main", ghBare)
	branchSyncMustGit(t, "--git-dir", gsBare, "push", ghBare, "refs/heads/main:refs/heads/main")
	featureSHA = branchSyncCommitOnParent(t, ghBare, base, "feature work, no PR opened")
	branchSyncGitCapture(t, ghBare, "update-ref", "refs/heads/feature", featureSHA)

	prov, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}

	rec = registry.Repo{
		ID:        repotest.ID("acme", "widgets"),
		Namespace: "acme", Name: "widgets", DefaultBranch: "main",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "widgets", RepoID: 42, InstallationID: 7},
	}

	s = withLocalGit(&Server{
		cfg:           &config.Config{RepoRoot: gsRoot},
		repos:         branchDeleteRepos{rec: rec},
		ghAppProvider: prov,
	})
	return s, rec, gsBare, ghBare, featureSHA
}

// TestRepoPullOverSizeCapRefused: the explicit repair pull (POST .../pull)
// refuses at the per-repo size cap the same way a push does (#197).
// PullFromGitHub's git fetch writes objects into the bare repo even for a
// dry run (only the ref update is skipped), so both modes must refuse
// up front rather than only the real sync.
func TestRepoPullOverSizeCapRefused(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "linked")
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "linked", registry.GitHubLink{
		Owner: "tester", Repo: "linked", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	// Over the 1-byte cap below: an empty repo stores nothing in the
	// storage core's truth.
	seedSparseBytes(t, registeredBare(t, srv, "tester", "linked"), 1<<10)
	srv.cfg.Limits.MaxRepoBytes = 1

	for _, dryRun := range []bool{false, true} {
		res := doAuthPOST(t, ts, "/api/v1/repos/tester/linked/pull",
			fmt.Sprintf(`{"dry_run":%v}`, dryRun), "test-token")
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("dry_run=%v status = %d; want 413. body=%s", dryRun, res.StatusCode, body)
		}
		if !strings.Contains(string(body), "repo_too_large") {
			t.Errorf("dry_run=%v body missing code=repo_too_large: %s", dryRun, body)
		}
		if strings.Contains(string(body), "—") {
			t.Errorf("dry_run=%v body contains an em-dash: %q", dryRun, body)
		}
	}
}

// TestPullDefaultBranchSkipsRepoOverSizeCap: the push-webhook fast path's
// background sync (#197) must skip a repo already at its size cap instead of
// growing it further, and must not error (best-effort: the next webhook or
// reconcile cycle retries once the cap is raised or the repo shrinks). GitHub's
// main is advanced ahead of local first, so a real (non-skipped) sync would
// fast-forward local main — proving the skip, not just an up-to-date no-op.
func TestPullDefaultBranchSkipsRepoOverSizeCap(t *testing.T) {
	t.Parallel()
	s, rec, gsBare, ghBare, _ := newBranchSyncFixture(t)
	before, exists := branchSyncLocalRef(t, gsBare, "main")
	if !exists {
		t.Fatal("refs/heads/main missing before test")
	}
	ahead := branchSyncCommitOnParent(t, ghBare, before, "github moved main ahead")
	branchSyncGitCapture(t, ghBare, "update-ref", "refs/heads/main", ahead)

	s.cfg.Limits.MaxRepoBytes = 1 // the seeded gs bare repo is already over this

	if err := s.pullBranch(context.Background(), &rec, rec.BaseBranch(), false); err != nil {
		t.Fatalf("pullBranch over cap: %v", err)
	}
	after, exists := branchSyncLocalRef(t, gsBare, "main")
	if !exists {
		t.Fatal("refs/heads/main missing after skipped sync")
	}
	if after != before {
		t.Fatalf("main = %s; want unchanged at %s (over-cap sync must skip the fetch entirely)", after, before)
	}
}

// TestReconcilePollSyncsNonDefaultBranch reproduces gitstack#152: a branch
// pushed to GitHub with no open PR against it is fetched once at import time
// and never again, because both the webhook push fast path and the reconcile
// poll's branch-sync backstop only ever advance the repo's default branch.
// After a poll cycle, "feature" — present on the fake GitHub remote,
// absent from the local mirror — must be synced into the local mirror under
// its real name.
func TestReconcilePollSyncsNonDefaultBranch(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	s, rec, gsBare, _, featureSHA := newBranchSyncFixture(t)
	s.repos = listOnlyRepos{repos: []registry.Repo{rec}}

	poller := githubinbound.NewPoller(&recordingProvider{}, nopInboundStore{})
	s.WithGitHubInbound(nopInboundStore{}, nil, poller, "secret")

	s.reconcileOnce(context.Background())

	got, exists := branchSyncLocalRef(t, gsBare, "feature")
	if !exists {
		t.Fatalf("local mirror has no refs/heads/feature after a poll cycle; " +
			"non-default branch never synced (gitstack#152)")
	}
	if got != featureSHA {
		t.Fatalf("local feature = %s; want synced to GitHub tip %s", got, featureSHA)
	}
}

// TestReconcilePollChecksOnlyBranchesOnGitHub: the branch-check backstop asks
// GitHub for check-runs by branch name, which 422s for a branch GitHub does
// not have. A forge branch merged and deleted on GitHub (or a gh-pr/<n> mirror
// ref) must be skipped, not counted as a reconcile error on every cycle.
func TestReconcilePollChecksOnlyBranchesOnGitHub(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	s, rec, gsBare, _, _ := newBranchSyncFixture(t)
	s.repos = listOnlyRepos{repos: []registry.Repo{rec}}
	main, _ := branchSyncLocalRef(t, gsBare, "main")
	branchSyncGitCapture(t, gsBare, "update-ref", "refs/heads/deleted-on-github", main)

	prov := &recordingProvider{}
	poller := githubinbound.NewPoller(prov, nopInboundStore{})
	s.WithGitHubInbound(nopInboundStore{}, nil, poller, "secret")

	s.reconcileOnce(context.Background())

	got := strings.Join(prov.checkRefs, ",")
	if got != "feature,main" {
		t.Fatalf("checked refs = %q; want %q (a branch absent on GitHub must be skipped)", got, "feature,main")
	}
	if snap := s.reconcileStatus(); snap.Errors != 0 {
		t.Fatalf("reconcile errors = %d; want 0", snap.Errors)
	}
}

// TestReconcilePollSkipsRepoOverSizeCap: the same reconcile poll backstop
// (#197) must skip a repo already at its size cap, so a repo sitting at the
// cap does not keep re-growing on every 15-minute cycle. Reuses the
// gitstack#152 fixture above: with the cap engaged, "feature" must stay
// absent from the local mirror instead of being synced in.
func TestReconcilePollSkipsRepoOverSizeCap(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	s, rec, gsBare, _, _ := newBranchSyncFixture(t)
	s.repos = listOnlyRepos{repos: []registry.Repo{rec}}
	s.cfg.Limits.MaxRepoBytes = 1 // the seeded gs bare repo is already over this

	poller := githubinbound.NewPoller(&recordingProvider{}, nopInboundStore{})
	s.WithGitHubInbound(nopInboundStore{}, nil, poller, "secret")

	s.reconcileOnce(context.Background())

	if _, exists := branchSyncLocalRef(t, gsBare, "feature"); exists {
		t.Fatal("refs/heads/feature synced into an over-cap repo; the reconcile poll must skip it")
	}
}

// TestRepoPullLowDiskRefused: the explicit repair pull (POST .../pull)
// writes fetched objects into the bare repo like a push, so while the
// volume is below the free-space low-water mark it returns the same
// storage_readonly refusal as every other write path (#198).
func TestRepoPullLowDiskRefused(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "linked")
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "linked", registry.GitHubLink{
		Owner: "tester", Repo: "linked", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	forceLowDisk(t, srv)

	res := doAuthPOST(t, ts, "/api/v1/repos/tester/linked/pull", `{}`, "test-token")
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "storage_readonly") {
		t.Errorf("body missing code=storage_readonly: %s", body)
	}
}

// TestPullDefaultBranchSkipsOnLowDisk: the push-webhook fast path's
// background sync must skip while the volume is below the low-water mark
// (#198) instead of writing fetched objects into it, and must not error
// (best-effort: the next webhook or reconcile cycle retries once space
// frees). GitHub's main is advanced ahead of local first, so a real sync
// would fast-forward local main; an unchanged ref proves the skip.
func TestPullDefaultBranchSkipsOnLowDisk(t *testing.T) {
	t.Parallel()
	s, rec, gsBare, ghBare, _ := newBranchSyncFixture(t)
	before, exists := branchSyncLocalRef(t, gsBare, "main")
	if !exists {
		t.Fatal("refs/heads/main missing before test")
	}
	ahead := branchSyncCommitOnParent(t, ghBare, before, "github moved main ahead")
	branchSyncGitCapture(t, ghBare, "update-ref", "refs/heads/main", ahead)

	forceLowDisk(t, s)

	if err := s.pullBranch(context.Background(), &rec, rec.BaseBranch(), false); err != nil {
		t.Fatalf("pullBranch on low disk: %v", err)
	}
	after, exists := branchSyncLocalRef(t, gsBare, "main")
	if !exists {
		t.Fatal("refs/heads/main missing after skipped sync")
	}
	if after != before {
		t.Fatalf("main = %s; want unchanged at %s (a low-disk sync must skip the fetch entirely)", after, before)
	}
}

// TestReconcilePollSkipsOnLowDisk: the reconcile poll's branch-sync backstop
// must also skip while the volume is below the mark (#198), so the
// 15-minute cycle does not keep writing into a nearly full volume. With the
// guard tripped, "feature" must stay absent from the local mirror.
func TestReconcilePollSkipsOnLowDisk(t *testing.T) {
	defer noReconcileJitter(t)()
	old := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = old }()

	s, rec, gsBare, _, _ := newBranchSyncFixture(t)
	s.repos = listOnlyRepos{repos: []registry.Repo{rec}}
	forceLowDisk(t, s)

	poller := githubinbound.NewPoller(&recordingProvider{}, nopInboundStore{})
	s.WithGitHubInbound(nopInboundStore{}, nil, poller, "secret")

	s.reconcileOnce(context.Background())

	if _, exists := branchSyncLocalRef(t, gsBare, "feature"); exists {
		t.Fatal("refs/heads/feature synced while the volume was low on space; the reconcile poll must skip it")
	}
}
