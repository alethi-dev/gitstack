package httpapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// dispatchTestRepo links tester/demo, which must exist, to GitHub through
// the local provider, whose workflow dispatches append to the returned
// actions dir's "dispatches" file. GitHub's copy of feat is at sha ("" for
// none).
func dispatchTestRepo(t *testing.T, srv *Server, sha string) (*registry.Repo, string) {
	t.Helper()
	root := t.TempDir()
	prov, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "demo", registry.GitHubLink{
		Owner: "tester", Repo: "demo", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(prov, githubapp.NewPendingStore(timeNow), nil)
	if sha != "" {
		setGitHubFeat(t, srv, sha)
	}
	rec, ok := srv.repos.Get(context.Background(), "tester", "demo")
	if !ok {
		t.Fatal("no repo")
	}
	return rec, filepath.Join(root, "tester", "demo.actions")
}

// setGitHubFeat records a successful mirror push of feat at sha.
func setGitHubFeat(t *testing.T, srv *Server, sha string) {
	t.Helper()
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "demo", "refs/heads/feat", sha, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		t.Fatal(err)
	}
}

func readDispatches(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "dispatches"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// One tip is started once per window: a second ask, even a concurrent one,
// reuses the run, and a new tip starts its own. Once the window passes the
// same tip can be started again.
func TestStartChecksDedupesByRepoAndTip(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	rec, dir := dispatchTestRepo(t, srv, "aaa")
	clock := time.Now()
	var mu sync.Mutex
	srv.checksStarted = newChecksDispatchStore(func() time.Time { mu.Lock(); defer mu.Unlock(); return clock })
	ctx := context.Background()

	var wg sync.WaitGroup
	results := make([]bool, 4)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			already, err := srv.startChecks(ctx, rec, "ci.yml", "feat", "aaa")
			if err != nil {
				t.Error(err)
			}
			results[i] = already
		}()
	}
	wg.Wait()
	started := 0
	for _, already := range results {
		if !already {
			started++
		}
	}
	if started != 1 || readDispatches(t, dir) != "ci.yml feat\n" {
		t.Fatalf("4 asks started %d runs, dispatches %q; want 1", started, readDispatches(t, dir))
	}
	if already, err := srv.startChecks(ctx, rec, "ci.yml", "feat", "bbb"); err != nil || already {
		t.Fatalf("new tip: already=%v err=%v; want a new run", already, err)
	}

	mu.Lock()
	clock = clock.Add(checksDispatchWindow + time.Minute)
	mu.Unlock()
	if already, err := srv.startChecks(ctx, rec, "ci.yml", "feat", "aaa"); err != nil || already {
		t.Fatalf("after the window: already=%v err=%v; want a new run", already, err)
	}
	if got := readDispatches(t, dir); got != "ci.yml feat\nci.yml feat\nci.yml feat\n" {
		t.Fatalf("dispatches = %q; want three", got)
	}
}

// A dispatch GitHub refuses is not remembered, so the next ask tries again.
func TestStartChecksForgetsRefusedDispatch(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	rec, dir := dispatchTestRepo(t, srv, "aaa")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forbidden"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := srv.startChecks(ctx, rec, "ci.yml", "feat", "aaa"); !errors.Is(err, githubapp.ErrActionsForbidden) {
		t.Fatalf("forbidden dispatch: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "forbidden")); err != nil {
		t.Fatal(err)
	}
	if already, err := srv.startChecks(ctx, rec, "ci.yml", "feat", "aaa"); err != nil || already {
		t.Fatalf("retry: already=%v err=%v; want the run started", already, err)
	}
}

// Only a GitHub-linked, mirrored repo can start CI, and a dispatch tests a
// tip only once GitHub's copy of the branch is at it.
func TestChecksDispatchableAndGitHubBranchAt(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	rec, _ := dispatchTestRepo(t, srv, "aaa")
	if !srv.checksDispatchable(rec) {
		t.Fatal("linked repo is not dispatchable")
	}
	unlinked := *rec
	unlinked.GitHubLink = registry.GitHubLink{}
	if srv.checksDispatchable(&unlinked) {
		t.Fatal("unlinked repo is dispatchable")
	}
	paused := *rec
	paused.GitHubLink.MirrorEnabled = false
	if srv.checksDispatchable(&paused) {
		t.Fatal("repo with the mirror off is dispatchable")
	}
	if !srv.githubBranchAt(context.Background(), rec, "feat", "aaa") || srv.githubBranchAt(context.Background(), rec, "feat", "bbb") || srv.githubBranchAt(context.Background(), rec, "other", "aaa") {
		t.Fatal("githubBranchAt does not follow the mirror status")
	}
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "demo", "refs/heads/feat", "aaa", time.Now().UTC().Format(time.RFC3339), "push refused"); err != nil {
		t.Fatal(err)
	}
	if srv.githubBranchAt(context.Background(), rec, "feat", "aaa") {
		t.Fatal("a failed mirror push reads as on GitHub")
	}
}
