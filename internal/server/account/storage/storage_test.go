package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/diskusage"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// fakeRepos is the minimum registry.Store a Counter touches: ListByNamespace.
// Every other method panics, so a Counter that reached for one would fail
// loudly in review rather than quietly working against a wider dependency.
type fakeRepos struct {
	rows map[string][]registry.Repo
	err  error
}

// A store that fails its read returns NO ROWS, not rows plus an error. That
// is what a real store does, and it is what makes the never-cache-an-errored-
// total tests discriminating: an errored total differs from a recovered one.
func (f *fakeRepos) ListByNamespace(ctx context.Context, ns string) ([]registry.Repo, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.rows[ns], nil
}

func (f *fakeRepos) Get(context.Context, string, string) (*registry.Repo, bool)   { panic("unused") }
func (f *fakeRepos) ByGitHubRepoID(context.Context, int64) (*registry.Repo, bool) { panic("unused") }
func (f *fakeRepos) List(ctx context.Context) []registry.Repo                     { panic("unused") }
func (f *fakeRepos) ListChecked(ctx context.Context) ([]registry.Repo, error)     { panic("unused") }
func (f *fakeRepos) Create(context.Context, registry.Repo) error                  { panic("unused") }
func (f *fakeRepos) SetVisibility(context.Context, string, string, registry.Visibility) error {
	panic("unused")
}
func (f *fakeRepos) SetGitHubLink(context.Context, string, string, registry.GitHubLink) error {
	panic("unused")
}
func (f *fakeRepos) SetGitHubMirrorStatus(ctx context.Context, _, _, _, _, _, _ string) error {
	panic("unused")
}
func (f *fakeRepos) SetGitHubMirrorRefStatus(ctx context.Context, _, _, _, _, _, _ string) error {
	panic("unused")
}
func (f *fakeRepos) SetGitHubStats(ctx context.Context, _, _ string, _ int, _ bool, _ string) error {
	panic("unused")
}
func (f *fakeRepos) DeleteGitHubMirrorRefStatus(ctx context.Context, _, _, _ string) error {
	panic("unused")
}
func (f *fakeRepos) ByIDs(context.Context, []string) ([]registry.Repo, error) { panic("unused") }
func (f *fakeRepos) ListGitHubMirrorRefStatus(ctx context.Context, _, _ string) ([]registry.MirrorRefStatus, error) {
	panic("unused")
}
func (f *fakeRepos) SetTagline(context.Context, string, string, string) error { panic("unused") }
func (f *fakeRepos) SetIcon(context.Context, string, string, []byte) error    { panic("unused") }
func (f *fakeRepos) Icon(context.Context, string, string) ([]byte, error)     { panic("unused") }
func (f *fakeRepos) RenameNamespace(_, _, _ string) error                     { panic("unused") }
func (f *fakeRepos) Delete(ctx context.Context, _, _ string) error            { panic("unused") }
func (f *fakeRepos) SetGrant(ctx context.Context, _, _, _ string, _ registry.Role, _ string) error {
	panic("unused")
}
func (f *fakeRepos) RemoveGrant(ctx context.Context, _, _, _ string) (bool, error) { panic("unused") }
func (f *fakeRepos) ByID(context.Context, string) (*registry.Repo, bool)           { panic("unused") }
func (f *fakeRepos) Rename(context.Context, string, string, string) error          { panic("unused") }
func (f *fakeRepos) SetArchived(context.Context, string, string, string, string) error {
	panic("unused")
}
func (f *fakeRepos) Redirect(context.Context, string, string) (registry.Redirect, error) {
	panic("unused")
}
func (f *fakeRepos) TakenOver(context.Context, string) ([]registry.TakenName, error) {
	panic("unused")
}
func (f *fakeRepos) ReleaseTakenOver(context.Context, string) (int, error) { panic("unused") }

// diskMeasurer measures the repos laid out under a root, as the git side
// does.
type diskMeasurer string

func (root diskMeasurer) RepoDiskBytes(_ context.Context, ns, name string) int64 {
	return diskusage.RepoBytes(filepath.Join(string(root), ns, name+".git"))
}

// dirRepo is the namespace and name of the repo dir <root>/<ns>/<name>.git.
func dirRepo(dir string) (ns, name string) {
	return filepath.Base(filepath.Dir(dir)), strings.TrimSuffix(filepath.Base(dir), ".git")
}

// bytesOf is RepoBytes of the repo at dir.
func (c Counter) bytesOf(dir string) int64 {
	ns, name := dirRepo(dir)
	return c.RepoBytes(context.Background(), ns, name)
}

// invalidate is Invalidate of the repo at dir.
func (c Counter) invalidate(dir string) {
	ns, name := dirRepo(dir)
	c.Invalidate(ns, name)
}

// keyOf is the cache key of the repo at dir.
func keyOf(dir string) string {
	ns, name := dirRepo(dir)
	return RepoKey(ns, name)
}

// makeRepo creates <root>/<ns>/<name>.git holding a single file of n bytes,
// plus a nested subdirectory file, so the walk is exercised on more than a
// flat directory.
func makeRepo(t *testing.T, root, ns, name string, n int) string {
	t.Helper()
	dir := filepath.Join(root, ns, name+".git")
	if err := os.MkdirAll(filepath.Join(dir, "objects", "ab"), 0o755); err != nil {
		t.Fatal(err)
	}
	half := n / 2
	if err := os.WriteFile(filepath.Join(dir, "blob"), make([]byte, n-half), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "objects", "ab", "loose"), make([]byte, half), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNamespaceBytesSumsRegisteredRepos(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "alice", "one", 1000)
	makeRepo(t, root, "alice", "two", 2000)
	makeRepo(t, root, "bob", "other", 9000)

	c := Counter{
		Measure: diskMeasurer(root),
		Repos: &fakeRepos{rows: map[string][]registry.Repo{
			"alice": {{ID: repotest.ID("alice", "one"), Namespace: "alice", Name: "one"}, {ID: repotest.ID("alice", "two"), Namespace: "alice", Name: "two"}},
			"bob":   {{ID: repotest.ID("bob", "other"), Namespace: "bob", Name: "other"}},
		}},
	}
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatalf("NamespaceBytes: %v", err)
	}
	if got != 3000 {
		t.Errorf("alice = %d; want 3000 (1000+2000, and bob's 9000 must not leak in)", got)
	}
}

// PUBLIC REPOS COUNT. Unlike the member count, storage does not care about
// visibility: a public repo occupies the same volume as a private one.
func TestNamespaceBytesCountsPublicRepos(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "alice", "pub", 1000)
	makeRepo(t, root, "alice", "priv", 500)

	c := Counter{
		Measure: diskMeasurer(root),
		Repos: &fakeRepos{rows: map[string][]registry.Repo{"alice": {
			{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", Visibility: registry.VisibilityPublic},
			{ID: repotest.ID("alice", "priv"), Namespace: "alice", Name: "priv", Visibility: registry.VisibilityPrivate},
		}}},
	}
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatalf("NamespaceBytes: %v", err)
	}
	if got != 1500 {
		t.Errorf("alice = %d; want 1500 (a public repo consumes pool storage too)", got)
	}
}

// An unregistered directory under <root>/<ns>/ is an orphan from a crashed
// deletion. It must NOT be charged to the namespace: the rollup enumerates
// the registry, not the filesystem.
func TestNamespaceBytesIgnoresUnregisteredOrphanDirs(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "alice", "real", 1000)
	makeRepo(t, root, "alice", "orphan", 8000) // on disk, not in the registry

	c := Counter{
		Measure: diskMeasurer(root),
		Repos: &fakeRepos{rows: map[string][]registry.Repo{
			"alice": {{ID: repotest.ID("alice", "real"), Namespace: "alice", Name: "real"}},
		}},
	}
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatalf("NamespaceBytes: %v", err)
	}
	if got != 1000 {
		t.Errorf("alice = %d; want 1000; an orphan directory must not eat the user's quota", got)
	}
}

// A registry read failure returns the best-effort total ALONGSIDE the error,
// and the caller is required to read that as "allow". Pinning it here so the
// fail-open contract cannot be quietly inverted.
func TestNamespaceBytesFailsOpenOnRegistryError(t *testing.T) {
	c := Counter{
		Measure: diskMeasurer(t.TempDir()),
		Repos:   &fakeRepos{err: errors.New("db down")},
	}
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err == nil {
		t.Fatal("want the registry error surfaced, got nil")
	}
	if got != 0 {
		t.Errorf("best-effort total = %d; want 0", got)
	}
}

// A best-effort (errored) total must never be cached, or one transient
// failure would pin an undercount for a whole TTL.
//
// TWO-SIDED, and that is the point: the errored call measures 0 (the fake
// store returns no rows when it fails, as a real one would) while the
// recovered call measures 1000. If the errored total were cached, the second
// call would be a cache hit returning 0 and this test would fail. Asserting
// only the recovered 1000 would pass in both worlds.
func TestNamespaceBytesDoesNotCacheErroredTotals(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "alice", "one", 1000)
	repos := &fakeRepos{
		rows: map[string][]registry.Repo{"alice": {{ID: repotest.ID("alice", "one"), Namespace: "alice", Name: "one"}}},
		err:  errors.New("db flaky"),
	}
	c := Counter{Measure: diskMeasurer(root), Repos: repos, Cache: NewCache()}

	got0, err := c.NamespaceBytes(context.Background(), "alice")
	if err == nil {
		t.Fatal("want an error on the first call")
	}
	if got0 != 0 {
		t.Errorf("errored total = %d; want 0 (a failed read yields no rows)", got0)
	}
	repos.err = nil
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got != 1000 {
		t.Errorf("after recovery = %d; want 1000 (the errored total must not have been cached)", got)
	}
}

// An already-canceled caller measures nothing and caches nothing.
//
// It short-circuits before the singleflight rather than joining one and
// racing its own ctx.Done against the result, so the outcome here is
// deterministic. Cancellation ARRIVING DURING a shared walk is a different
// case with a different answer (the walk survives, the caller stops waiting);
// singleflight_test.go covers it.
func TestNamespaceBytesStopsOnCanceledContext(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "alice", "one", 1000)
	makeRepo(t, root, "alice", "two", 2000)
	makeRepo(t, root, "alice", "three", 4000)

	c := Counter{
		Measure: diskMeasurer(root),
		Repos: &fakeRepos{rows: map[string][]registry.Repo{"alice": {
			{ID: repotest.ID("alice", "one"), Namespace: "alice", Name: "one"},
			{ID: repotest.ID("alice", "two"), Namespace: "alice", Name: "two"},
			{ID: repotest.ID("alice", "three"), Namespace: "alice", Name: "three"},
		}}},
		Cache: NewCache(),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := c.NamespaceBytes(ctx, "alice")
	if err == nil {
		t.Fatal("want the cancellation surfaced, got nil")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v; want context.Canceled", err)
	}
	if got != 0 {
		t.Errorf("canceled total = %d; want 0 (nothing was measured, so nothing may be reported)", got)
	}

	// The truncated total must not have been cached: a fresh ctx sees the
	// full number.
	full, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if full != 7000 {
		t.Errorf("fresh-ctx total = %d; want 7000 (the canceled partial was cached)", full)
	}
}

// The zero Counter measures nothing rather than panicking, so partially
// wired servers degrade instead of crashing.
func TestZeroCounterIsUsable(t *testing.T) {
	var c Counter
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if got != 0 || err != nil {
		t.Errorf("zero Counter = (%d, %v); want (0, nil)", got, err)
	}
	c.Invalidate("alice", "demo") // nil cache must tolerate this
}
