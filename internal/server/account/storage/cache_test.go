package storage

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestCacheTTLAndInvalidate is the repo-size cache test, moved here with
// the code it covers: the measurement is a full repo walk, so it is cached
// (the walk otherwise ran unthrottled on every advertise and RPC). Within the
// TTL the cached reading is returned; Invalidate (what handleRPC does after a
// receive-pack) forces an immediate re-measure; an expired entry re-measures
// on its own.
func TestCacheTTLAndInvalidate(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "alice", "demo.git")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(n int) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "blob"), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := Counter{Measure: diskMeasurer(root), Cache: NewCache()}

	write(100)
	if got := c.bytesOf(dir); got != 100 {
		t.Fatalf("initial bytes = %d; want 100", got)
	}
	write(500)
	if got := c.bytesOf(dir); got != 100 {
		t.Errorf("within-TTL bytes = %d; want the cached 100", got)
	}
	c.invalidate(dir)
	if got := c.bytesOf(dir); got != 500 {
		t.Errorf("post-invalidate bytes = %d; want the re-measured 500", got)
	}
	// Expiry: shrink the TTL rather than sleeping through the real one.
	defer SetTTLForTest(0)()
	write(900)
	if got := c.bytesOf(dir); got != 900 {
		t.Errorf("post-expiry bytes = %d; want the re-measured 900", got)
	}
}

// Invalidating a repo MUST also drop its namespace rollup. Without this a
// push would refresh the per-repo cap but leave the pool reading a full TTL
// stale, and the pool is the gate that freezes the whole namespace.
func TestInvalidateRepoAlsoDropsItsNamespaceRollup(t *testing.T) {
	root := t.TempDir()
	dir := makeRepo(t, root, "alice", "demo", 1000)
	c := Counter{
		Measure: diskMeasurer(root),
		Repos: &fakeRepos{rows: map[string][]registry.Repo{
			"alice": {{ID: repotest.ID("alice", "demo"), Namespace: "alice", Name: "demo"}},
		}},
		Cache: NewCache(),
	}

	if got, _ := c.NamespaceBytes(context.Background(), "alice"); got != 1000 {
		t.Fatalf("initial pool = %d; want 1000", got)
	}
	// Grow the repo the way a push would, then invalidate only the repo.
	if err := os.WriteFile(filepath.Join(dir, "blob2"), make([]byte, 4000), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.NamespaceBytes(context.Background(), "alice"); got != 1000 {
		t.Errorf("pool before invalidate = %d; want the cached 1000", got)
	}
	c.invalidate(dir)
	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got != 5000 {
		t.Errorf("pool after invalidating the repo = %d; want the re-measured 5000", got)
	}
}

func TestNamespaceDirOfPath(t *testing.T) {
	tests := []struct{ path, want string }{
		{"/srv/repos/alice/demo.git", "/srv/repos/alice"},
		{"/srv/repos/acme/widgets.git", "/srv/repos/acme"},
		{"/srv/repos/alice/demo.git/", "/srv/repos/alice"}, // trailing separator
		// Not a bare-repo path: the GitHub import's staging clone and any
		// other temp directory must resolve to no namespace dir, so
		// invalidating one cannot evict an unrelated namespace's rollup.
		{"/tmp/gitstack-import-123/staging", ""},
		{"/tmp/staging.tmp", ""},
		{"demo.git", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := NamespaceDirOfPath(tt.path); got != tt.want {
			t.Errorf("NamespaceDirOfPath(%q) = %q; want %q", tt.path, got, tt.want)
		}
	}
}

// THE GENERATION-GUARD TEST, repo level. An Invalidate that lands between a
// measurement's start and its cache write must win: the put is dropped, the
// cache holds NOTHING afterwards, and the next reader re-measures. Without
// the generation guard the older walk's number overwrites the invalidation
// and sits in the map for a full TTL — after a repo DELETE that is an
// OVER-count, the one staleness direction here that refuses a user who just
// did what the refusal told them to do.
//
// The interleave is the repoMeasureStartedForTest seam: the repo-level
// measurement is a bare filepath.WalkDir with no registry read to hook, so
// the seam fires inside the capture-to-put window deterministically — no
// goroutines, no timing.
func TestInvalidateMidMeasurementDropsRepoPut(t *testing.T) {
	root := t.TempDir()
	dir := makeRepo(t, root, "alice", "demo", 1000)
	other := makeRepo(t, root, "alice", "other", 500)
	c := Counter{Measure: diskMeasurer(root), Cache: NewCache()}

	c.repoMeasureStartedForTest = func(key string) { c.Cache.Invalidate(key) }
	if got := c.bytesOf(dir); got != 1000 {
		t.Fatalf("measured bytes = %d; want 1000 (the caller still gets its own measurement)", got)
	}
	if n, ok := c.Cache.CachedRepoBytes(keyOf(dir)); ok {
		t.Errorf("mid-measurement invalidation was overwritten: cached %d; want nothing cached", n)
	}

	// PER-KEY, and provably so: an unrelated repo's invalidation during the
	// walk must not drop this key's put. This also pins the comparison as
	// "moved since capture", not "never invalidated" — dir's generation is
	// already nonzero from the invalidation above, and the put must land.
	c.repoMeasureStartedForTest = func(string) { c.invalidate(other) }
	if got := c.bytesOf(dir); got != 1000 {
		t.Fatalf("re-measured bytes = %d; want 1000", got)
	}
	if _, ok := c.Cache.CachedRepoBytes(keyOf(dir)); !ok {
		t.Error("an unrelated key's invalidation dropped the put; the guard must be per-key")
	}
}

// hookedRepos runs onList inside the rollup, after the namespace generation
// is captured and before any measuring happens — the deterministic
// interleave point for the namespace-level generation-guard test.
type hookedRepos struct {
	fakeRepos
	calls  atomic.Int64
	onList func()
}

func (r *hookedRepos) ListByNamespace(ctx context.Context, ns string) ([]registry.Repo, error) {
	r.calls.Add(1)
	if r.onList != nil {
		r.onList()
	}
	return r.fakeRepos.ListByNamespace(ctx, ns)
}

// THE GENERATION-GUARD TEST, namespace level. Same invariant as the repo
// level, driven through the real rollup path: singleflight, detached walk
// context, and the registry read all sit between the generation capture and
// the put, and the invalidation lands inside that window. This is the shape
// Forget alone cannot close — the forgotten flight still finishes and still
// attempts its put; the generation is what keeps that put out of the map.
func TestInvalidateMidRollupDropsNamespacePut(t *testing.T) {
	root := t.TempDir()
	dir := makeRepo(t, root, "alice", "demo", 1000)
	repos := &hookedRepos{fakeRepos: fakeRepos{rows: map[string][]registry.Repo{
		"alice": {{ID: repotest.ID("alice", "demo"), Namespace: "alice", Name: "demo"}},
	}}}
	c := Counter{Measure: diskMeasurer(root), Repos: repos, Cache: NewCache()}
	var once sync.Once
	repos.onList = func() { once.Do(func() { c.invalidate(dir) }) }

	got, err := c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got != 1000 {
		t.Fatalf("rollup total = %d; want 1000 (the caller still gets its own measurement)", got)
	}
	key := "alice"
	if n, ok := c.Cache.namespace(key); ok {
		t.Errorf("mid-rollup invalidation was overwritten: cached %d; want nothing cached", n)
	}

	// The guard drops one write, it does not wedge the key: the next caller
	// re-measures and its post-invalidation rollup caches normally.
	got, err = c.NamespaceBytes(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got != 1000 {
		t.Fatalf("re-measured total = %d; want 1000", got)
	}
	if n := repos.calls.Load(); n != 2 {
		t.Errorf("rollups = %d; want 2 (nothing was cached, so the second call must re-measure)", n)
	}
	if _, ok := c.Cache.namespace(key); !ok {
		t.Error("the post-invalidation rollup did not cache; the guard must only drop stale writes")
	}
}

// A nil *Cache is a valid "do not cache": every method tolerates it and the
// Counter simply recomputes.
func TestNilCacheRecomputes(t *testing.T) {
	root := t.TempDir()
	dir := makeRepo(t, root, "alice", "demo", 1000)
	var c Counter
	c.Measure = diskMeasurer(root)
	if got := c.bytesOf(dir); got != 1000 {
		t.Fatalf("nil-cache RepoBytes = %d; want 1000", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "blob2"), make([]byte, 500), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := c.bytesOf(dir); got != 1500 {
		t.Errorf("nil-cache RepoBytes after growth = %d; want the fresh 1500", got)
	}
	if _, ok := c.Cache.CachedRepoBytes(keyOf(dir)); ok {
		t.Error("a nil cache reported a hit")
	}
}
