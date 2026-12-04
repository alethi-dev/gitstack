package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The reconcile backstop must also retry failing mirror pushes (#248): a
// transient push failure leaves a failing per-ref row that nothing else
// re-attempts, so the poll re-enqueues it and the mirror converges without a
// manual resync.
func TestReconcileOnceRetriesFailingMirrorRefs(t *testing.T) {
	defer noReconcileJitter(t)()
	oldStagger := reconcileStagger
	reconcileStagger = 0
	defer func() { reconcileStagger = oldStagger }()

	// The GitStack bare repo, at the layout gsrepo.Path expects.
	repoRoot := repocachetest.Root(t)
	bare := repotest.Path(repoRoot, "acme", "app")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=main", bare))
	sha := commitOnBare(t, bare, "tip")
	must(t, newGitCmd(bare, "update-ref", "refs/heads/feature", sha))

	// The "GitHub" side, reachable through the local provider.
	ghRoot := t.TempDir()
	target := filepath.Join(ghRoot, "acme", "app.git")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", target))
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}

	store := registry.NewSQLiteStore(dbtest.Open(t))
	rec := registry.Repo{
		ID:        repotest.ID("acme", "app"),
		Namespace: "acme", Name: "app", OwnerULID: "01J000000000000000000000A0",
		CreatedAt: "2026-08-01T00:00:00Z", Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{
			Owner: "acme", Repo: "app", RepoID: 100, InstallationID: 1, MirrorEnabled: true,
		},
	}
	if err := store.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	// The stuck state: one failing push outcome, nothing confirmed on GitHub
	// (the first push never arrived), nothing pending in any queue.
	when := time.Now().UTC().Format(time.RFC3339)
	if err := store.SetGitHubMirrorRefStatus(context.Background(), "acme", "app", "refs/heads/feature", "", when, "remote: Repository not found."); err != nil {
		t.Fatal(err)
	}

	s := withLocalGit(&Server{
		cfg:      &config.Config{RepoRoot: repoRoot},
		repos:    store,
		ghPoller: githubinbound.NewPoller(&recordingProvider{}, nopInboundStore{}),
		mirror:   testMirror(t, repoRoot, store, provider),
	})

	s.reconcileOnce(context.Background())

	// The retry is enqueued without waiting. Poll for the per-ref row to
	// clear — it is written by recordOutcome after the push completes, so it
	// is the last observable step — then check the mirror ref.
	rowClean := func() bool {
		rows, err := store.ListGitHubMirrorRefStatus(context.Background(), "acme", "app")
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.Ref == "refs/heads/feature" {
				return row.Error == ""
			}
		}
		return false
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !rowClean() {
		time.Sleep(10 * time.Millisecond)
	}
	if !rowClean() {
		t.Fatal("per-ref row still failing after reconcile retry (reconcile never retried the failing push)")
	}
	got, err := newGitCmd(target, "rev-parse", "--verify", "refs/heads/feature").Output()
	if err != nil || strings.TrimSpace(string(got)) != sha {
		t.Fatalf("mirror feature = (%q, %v); want %s", strings.TrimSpace(string(got)), err, sha)
	}
}

// commitOnBare writes an empty-tree commit in bare and returns its SHA.
func commitOnBare(t *testing.T, bare, msg string) string {
	t.Helper()
	tree, err := newGitCmd(bare, "mktree").Output()
	if err != nil {
		t.Fatal(err)
	}
	out, err := newGitCmd(bare, "commit-tree", strings.TrimSpace(string(tree)), "-m", msg).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
