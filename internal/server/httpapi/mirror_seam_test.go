package httpapi

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// countingProvider wraps a Provider and counts RemoteURL entries. The mirror
// queue calls RemoteURL exactly once per attempted push, so the counter tells
// a test how many pushes a server action enqueued (queue drains are FIFO per
// repo, so counting after a known push completed is race-free).
type countingProvider struct {
	githubapp.Provider
	calls atomic.Int32
}

func (p *countingProvider) RemoteURL(ctx context.Context, link registry.GitHubLink) (string, error) {
	p.calls.Add(1)
	return p.Provider.RemoteURL(ctx, link)
}

// installTestMirror links ns/name to a local bare "GitHub" target repo and
// wires a real *githubapp.Mirror through srv, so handler-enqueued mirror
// pushes land somewhere a test can observe them. Returns the target bare path
// and the counting provider.
func installTestMirror(t *testing.T, srv *Server, ns, name string) (string, *countingProvider) {
	t.Helper()
	ghRoot := t.TempDir()
	target := filepath.Join(ghRoot, ns, name+".git")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", target))
	base, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	provider := &countingProvider{Provider: base}
	if err := srv.repos.SetGitHubLink(context.Background(), ns, name, registry.GitHubLink{
		Owner: ns, Repo: name, InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow),
		testMirror(t, srv.cfg.RepoRoot, srv.repos, provider))
	return target, provider
}

// seedMirrorTarget pushes sha to ref on the target so forge and mirror share
// history before the action under test.
func seedMirrorTarget(t *testing.T, bare, target, ref, sha string) {
	t.Helper()
	must(t, newGitCmd(bare, "push", target, sha+":"+ref))
}

// waitMirrorRef polls the target until ref equals want, failing after a
// deadline. The mirror queue pushes asynchronously, so the test must wait.
func waitMirrorRef(t *testing.T, target, ref, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		out, err := newGitCmd(target, "rev-parse", "--verify", ref).Output()
		if err == nil {
			got = strings.TrimSpace(string(out))
			if got == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("mirror %s = %q; want %s (mirror push never arrived)", ref, got, want)
}

// mirrorBarrier enqueues one push of sha to ref through srv.mirror and waits
// for it. Because per-repo pushes drain FIFO, once the barrier completes every
// push enqueued before it has also completed, making a follow-up call-count
// assertion sound.
func mirrorBarrier(t *testing.T, srv *Server, ns, name, ref, sha string) {
	t.Helper()
	rec, ok := srv.repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("repo %s/%s not found", ns, name)
	}
	tickets := srv.mirror.EnqueueRepo(context.Background(), *rec, []githubapp.RefUpdate{
		{Old: githubapp.ZeroSHA, New: sha, Ref: ref},
	})
	if len(tickets) != 1 {
		t.Fatalf("barrier enqueue returned %d tickets; want 1", len(tickets))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, done := tickets[0].Wait(ctx)
	if !done {
		t.Fatal("barrier mirror push did not complete in time")
	}
	if out.Err != nil {
		t.Fatalf("barrier mirror push failed: %v", out.Err)
	}
}
