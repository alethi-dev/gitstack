package githubapp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// leaseRepo wires up a GitStack bare ("source") and a GitHub bare ("target")
// that both start at the same base commit, and returns the mirror plus the two
// repo paths and the base SHA.
func leaseRepo(t *testing.T) (m *Mirror, rec registry.Repo, source, target, base string) {
	t.Helper()
	// Failure-inducing tests must not sit through the production in-queue
	// retry schedule; tests exercising the retries override this again.
	setMirrorRetryDelays(t, nil)
	root := t.TempDir()
	source = filepath.Join(root, "gitstack.git")
	target = filepath.Join(root, "dev", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "", "init", "--bare", "--initial-branch=main", source)
	mustGit(t, "", "init", "--bare", "--initial-branch=main", target)

	base = commitEmpty(t, source, "base")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", base)
	// Seed the target with the same base so both sides share history.
	mustGit(t, "", "--git-dir", source, "push", target, "refs/heads/main:refs/heads/main")

	store := registry.NewPostgresStore(dbtest.Open(t))
	rec = registry.Repo{
		ID:        repotest.ID("dev", "repo"),
		Namespace: "dev", Name: "repo", OwnerULID: "01J000000000000000000000A0",
		CreatedAt: "2026-06-04T00:00:00Z", Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{
			Owner: "dev", Repo: "upstream", InstallationID: 1, MirrorEnabled: true,
		},
	}
	if err := store.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	m = &Mirror{Git: newTestGit(source, &localProvider{root: root}, store), Repos: store}
	return m, rec, source, target, base
}

// commitChildOn writes a commit with the given parent and message in bare and
// returns its SHA. Different messages off the same parent yield divergent SHAs.
func commitChildOn(t *testing.T, bare, parent, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(gitCapture(t, bare, "mktree"))
	out := gitCapture(t, bare, "commit-tree", tree, "-p", parent, "-m", msg)
	return strings.TrimSpace(out)
}

// mirrorSync enqueues one update and waits for its serialized push to finish.
func mirrorSync(t *testing.T, m *Mirror, rec registry.Repo, u RefUpdate) error {
	t.Helper()
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{u})
	if len(tickets) != 1 {
		t.Fatalf("EnqueueRepo returned %d tickets; want 1", len(tickets))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, done := tickets[0].Wait(ctx)
	if !done {
		t.Fatal("mirror push did not complete in time")
	}
	return out.Err
}

// A land built on a stale base must NOT clobber the GitHub branch when GitHub
// has advanced past that base out-of-band (e.g. PRs merged on GitHub directly).
// The mirror leases the push to the base it built on, so a divergent push is
// rejected instead of force-overwriting real history.
func TestMirrorRejectsStaleBasePush(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	// GitHub advanced main past the base, out-of-band.
	ghTip := commitChildOn(t, target, base, "github advance")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", ghTip)

	// GitStack landed onto its stale snapshot of the base.
	landed := commitChildOn(t, source, base, "gitstack land")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", landed)

	err := mirrorSync(t, m, rec,
		RefUpdate{Old: base, New: landed, Ref: "refs/heads/main"})
	if err == nil {
		t.Fatal("mirror push of a stale-base land succeeded; want rejection (would clobber GitHub main)")
	}

	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != ghTip {
		t.Fatalf("GitHub main = %s; want it unchanged at %s (the out-of-band advance)", got, ghTip)
	}
	fresh, _ := m.Repos.Get(context.Background(), "dev", "repo")
	if fresh.GitHubLink.LastMirrorError == "" {
		t.Error("expected a recorded mirror error after a rejected push")
	}
	refs, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil || len(refs) != 1 || refs[0].Ref != "refs/heads/main" || refs[0].Error == "" {
		t.Errorf("per-ref status = (%+v, %v); want a failing refs/heads/main row", refs, err)
	}
}

// A legitimate non-fast-forward push (e.g. a rebased review branch) must still
// succeed when the caller's expected old value matches what GitHub actually has.
// This guards against "fixing" the clobber by switching to a plain (non-force)
// push, which would break every intended branch rewrite.
func TestMirrorAllowsLeasedForcePush(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	// GitHub is at v1; GitStack knows it (Old == v1) and rewrites it to v1'.
	v1 := commitChildOn(t, source, base, "v1")
	mustGit(t, "", "--git-dir", source, "push", target, v1+":refs/heads/main")
	v1prime := commitChildOn(t, source, base, "v1-rewrite")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", v1prime)

	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: v1, New: v1prime, Ref: "refs/heads/main"}); err != nil {
		t.Fatalf("leased force push failed: %v", err)
	}

	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main"))
	if got != v1prime {
		t.Fatalf("GitHub main = %s; want the rewritten tip %s", got, v1prime)
	}
}
