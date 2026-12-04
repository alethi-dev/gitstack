package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// writer drives a repo's truth through server a's commit step, so the
// sync tests read real packs and rows.
type writer struct {
	t    *testing.T
	s    *server
	repo string
}

func (e *env) writer(t *testing.T) *writer {
	t.Helper()
	s := e.server(t, "writer", serverOpts{})
	repo := e.newRepo(t)
	return &writer{t: t, s: s, repo: repo}
}

// do runs fn under a fresh write operation.
func (wr *writer) do(fn func(w *Write)) {
	wr.t.Helper()
	w := wr.s.begin(wr.t, wr.repo)
	defer end(wr.t, w)
	fn(w)
}

// set points each ref at a new commit (one transaction per ref) and
// returns the commits.
func (wr *writer) set(refs ...string) map[string]string {
	wr.t.Helper()
	out := map[string]string{}
	wr.do(func(w *Write) {
		for _, r := range refs {
			c := commitIn(wr.t, w.Dir(), "", map[string]string{r: r + fmt.Sprint(len(out))}, r)
			wr.s.must(wr.t, w, "", "update-ref", r, c)
			out[r] = c
		}
	})
	return out
}

func (wr *writer) del(refs ...string) {
	wr.t.Helper()
	wr.do(func(w *Write) {
		for _, r := range refs {
			wr.s.must(wr.t, w, "", "update-ref", "-d", r)
		}
	})
}

func sync1(t *testing.T, s *server, repo string) SyncResult {
	t.Helper()
	res, err := s.m.Sync(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func dirOf(s *server, repo string) string { return filepath.Join(s.m.opts.Root, repo+".git") }

// A cold cache downloads every live pack and writes every ref, and points
// HEAD at the default branch.
func TestColdFill(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic", "refs/gitstack/reviews/R1/meta")
	b := e.server(t, "b", serverOpts{})
	res := sync1(t, b, wr.repo)
	if !res.Full || res.Version != 3 || res.Packs != 3 || res.Refs != 3 {
		t.Fatalf("cold fill %+v", res)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
	if head := plain(t, dirOf(b, wr.repo), "", "symbolic-ref", "HEAD"); head != "refs/heads/main" {
		t.Fatalf("HEAD = %s", head)
	}
	if res := sync1(t, b, wr.repo); !res.Current {
		t.Fatalf("second sync %+v, want current after one read", res)
	}
}

// A warm cache reads only what changed since its version.
func TestIncrementalSync(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	wr.set("refs/heads/topic")
	wr.del("refs/heads/main")
	res := sync1(t, b, wr.repo)
	if res.Full || res.Packs != 1 || res.Refs != 2 || res.Version != 4 {
		t.Fatalf("incremental sync %+v", res)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
}

// Sync tests: a ref deleted and created again.
func TestSyncDeleteThenRecreate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/gitstack/github-incoming/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	wr.del("refs/gitstack/github-incoming/main")
	again := wr.set("refs/gitstack/github-incoming/main")
	if res := sync1(t, b, wr.repo); res.Full {
		t.Fatalf("sync %+v, want incremental", res)
	}
	if got := cacheRefsOf(t, dirOf(b, wr.repo))["refs/gitstack/github-incoming/main"]; got != again["refs/gitstack/github-incoming/main"] {
		t.Fatalf("recreated ref = %s", got)
	}
}

// Sync step 4: deletes go first, so a directory/file swap applies in
// either direction.
func TestSyncDirectoryFileSwap(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/a")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	wr.del("refs/heads/a")
	wr.set("refs/heads/a/b")
	if res := sync1(t, b, wr.repo); res.Full {
		t.Fatalf("file to directory: %+v, want incremental", res)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
	wr.del("refs/heads/a/b")
	wr.set("refs/heads/a")
	if res := sync1(t, b, wr.repo); res.Full {
		t.Fatalf("directory to file: %+v, want incremental", res)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
}

// A ref the cache holds with no row (a writer the hook never saw) can
// block an incremental sync with a D/F conflict; sync falls back to a full
// one, which also deletes the stray ref.
func TestSyncFallsBackToFullOnAStrayRef(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	main := wr.set("refs/heads/main")["refs/heads/main"]
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	plain(t, dirOf(b, wr.repo), "", "update-ref", "refs/heads/q", main) // hooks off: no row
	wr.set("refs/heads/q/r")
	if res := sync1(t, b, wr.repo); !res.Full {
		t.Fatalf("sync %+v, want the full fallback", res)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
}

// A server starting on a dead one's cache folder removes the lock files
// a git killed with it left (a write waiting on the commit step's hook
// holds refs/heads/<ref>.lock and HEAD.lock; a nested review ref, the
// reflog, gc and the pack indexes have theirs), which would otherwise
// refuse every later sync and write of those refs on this server, and the
// commit step's upload scratch, and marks the cache dirty. A lock in a
// folder that is not a cache is left.
func TestNewClearsADeadProcessesLocks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	root := t.TempDir()
	b := e.server(t, "b", serverOpts{root: root})
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	locks := []string{"HEAD.lock", "packed-refs.lock", "gc.pid", "refs/heads/main.lock",
		"refs/gitstack/reviews/R1/patchsets/1.lock", "logs/refs/heads/main.lock",
		"objects/info/commit-graph.lock", "objects/pack/multi-pack-index.lock",
		"objects/pack/tmp_upload_123/pack-x.pack"}
	for _, l := range locks {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, l)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, l), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(root, "not-a-cache", "refs.lock")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	wr.set("refs/heads/main")

	next := e.server(t, "next", serverOpts{root: root})
	for _, l := range append(locks, "objects/pack/tmp_upload_123") {
		if _, err := os.Stat(filepath.Join(dir, l)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived the restart: %v", l, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a lock outside the caches was removed: %v", err)
	}
	if st := diskStateOf(t, dir); !st.Dirty {
		t.Fatalf("cache state %+v after the restart, want dirty", st)
	}
	if res := sync1(t, next, wr.repo); !res.Full {
		t.Fatalf("sync %+v, want a full one", res)
	}
	e.wantMatch(t, wr.repo, dir)
}

// Sync tests: a tombstone older than the horizon. Its row is gone, so a
// cache older than the horizon cold-fills and still loses the ref.
func TestSyncPastTheTombstoneHorizon(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/gone") // v1, v2
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	wr.del("refs/heads/gone") // v3
	wr.set("refs/heads/new")  // v4
	if _, err := e.refs.DropTombstones(context.Background(), wr.repo, 3); err != nil {
		t.Fatal(err)
	}
	res := sync1(t, b, wr.repo)
	if !res.Full {
		t.Fatalf("sync %+v, want a full sync past the horizon", res)
	}
	if _, ok := cacheRefsOf(t, dirOf(b, wr.repo))["refs/heads/gone"]; ok {
		t.Fatal("deleted ref survived the horizon")
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))

	// A cache at or past the horizon still syncs incrementally.
	wr.set("refs/heads/newer")
	if res := sync1(t, b, wr.repo); res.Full {
		t.Fatalf("sync %+v, want incremental", res)
	}
}

// Sync tests: two syncs of one repo at once on one server run one after
// the other and both see the truth.
func TestTwoSyncsAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/a", "refs/heads/b", "refs/heads/c")
	b := e.server(t, "b", serverOpts{})
	var wg sync.WaitGroup
	results := make([]SyncResult, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Go(func() { results[i], errs[i] = b.m.Sync(context.Background(), wr.repo) })
	}
	wg.Wait()
	full := 0
	for i, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
		if results[i].Full {
			full++
		}
	}
	if full != 1 {
		t.Fatalf("%d full syncs, want exactly one (the rest find the cache current): %+v", full, results)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
	leftovers, _ := filepath.Glob(filepath.Join(dirOf(b, wr.repo), "objects", "pack", "tmp_*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}

// Sync tests: a snapshot taken while commits land. Each sync's refs are
// exactly the truth at the version it recorded, never a mix of two.
func TestSyncWhileCommitsLand(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	b := e.server(t, "b", serverOpts{})
	const n = 25

	var mu sync.Mutex
	history := map[int64]map[string]string{0: {}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := wr.s.begin(t, wr.repo)
		defer w.End(context.Background())
		parent := ""
		for i := range n {
			c := commitIn(t, w.Dir(), parent, map[string]string{"f": fmt.Sprint(i)}, "c")
			old := parent
			if old == "" {
				old = zeroOID
			}
			// Each write moves main and adds or drops a side ref, in one
			// transaction, so a torn read would show.
			side := fmt.Sprintf("refs/heads/side-%d", i)
			stdin := fmt.Sprintf("update refs/heads/main %s %s\ncreate %s %s\n", c, old, side, c)
			if i > 0 {
				stdin += fmt.Sprintf("delete refs/heads/side-%d\n", i-1)
			}
			if r := wr.s.run(t, w, w.Dir(), stdin, "update-ref", "--stdin"); r.code != 0 {
				t.Errorf("write %d: %s", i, r.err)
				return
			}
			refs := cacheRefsOf(t, w.Dir())
			v := diskStateOf(t, w.Dir()).Version
			mu.Lock()
			history[v] = refs
			mu.Unlock()
			parent = c
		}
	}()
	checked := 0
	intermediate := 0
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		res, err := b.m.Sync(context.Background(), wr.repo)
		if err != nil {
			t.Fatal(err)
		}
		if res.Version > 0 && res.Version < n {
			intermediate++
		}
		got := cacheRefsOf(t, dirOf(b, wr.repo))
		for {
			mu.Lock()
			want, ok := history[res.Version]
			mu.Unlock()
			if ok {
				if !maps.Equal(got, want) {
					t.Fatalf("cache at version %d holds %v, truth then was %v", res.Version, got, want)
				}
				break
			}
			// The writer records a version just after committing it.
			select {
			case <-done:
				mu.Lock()
				_, ok = history[res.Version]
				mu.Unlock()
				if !ok {
					t.Fatalf("synced to version %d, which the writer never recorded", res.Version)
				}
			default:
			}
		}
		checked++
	}
	if intermediate == 0 {
		t.Fatalf("none of %d syncs landed between the first and last write: the test raced nothing", checked)
	}
	sync1(t, b, wr.repo)
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
	t.Logf("%d syncs checked against %d writes, %d at an intermediate version", checked, n, intermediate)
}

// Rule 9: a damaged download is refused and never placed in the cache;
// the next sync downloads it again.
func TestDamagedDownloadIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	e.objs.CorruptGets(1)
	_, err := b.m.Sync(context.Background(), wr.repo)
	if !errors.Is(err, ErrDamagedPack) {
		t.Fatalf("sync of a damaged pack: %v", err)
	}
	packs, _ := filepath.Glob(filepath.Join(dirOf(b, wr.repo), "objects", "pack", "*"))
	if len(packs) != 0 {
		t.Fatalf("damaged sync left %v", packs)
	}
	sync1(t, b, wr.repo)
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
}

// The damage checks themselves: a flipped byte anywhere in the pack or
// the index is caught, and a pack checked as it streams in pieces of any
// size reads the same as one checked whole.
func TestVerifyPackAndIndex(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	pack, _ := filepath.Glob(filepath.Join(dirOf(b, wr.repo), "objects", "pack", "pack-*.pack"))
	if len(pack) != 1 {
		t.Fatalf("packs %v", pack)
	}
	sum := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(pack[0]), "pack-"), ".pack")
	idx := strings.TrimSuffix(pack[0], ".pack") + ".idx"
	if err := verifyPack(pack[0], sum); err != nil {
		t.Fatal(err)
	}
	if err := verifyIndex(idx, sum); err != nil {
		t.Fatal(err)
	}
	whole, _ := os.ReadFile(pack[0])
	for _, piece := range []int{1, 3, 19, 20, 21, 4096, len(whole)} {
		ph := newPackHash()
		for rest := whole; len(rest) > 0; {
			n := min(piece, len(rest))
			ph.Write(rest[:n])
			rest = rest[n:]
		}
		if err := ph.check(sum); err != nil {
			t.Errorf("the pack written %d bytes at a time: %v", piece, err)
		}
	}
	for _, short := range [][]byte{nil, whole[:3], whole[:23], whole[:len(whole)-1]} {
		ph := newPackHash()
		ph.Write(short)
		if err := ph.check(sum); !errors.Is(err, ErrDamagedPack) {
			t.Errorf("the pack cut to %d bytes: %v", len(short), err)
		}
	}
	for _, path := range []string{pack[0], idx} {
		body, _ := os.ReadFile(path)
		for _, at := range []int{12, len(body) / 2, len(body) - 1} {
			bad := append([]byte(nil), body...)
			bad[at] ^= 0x40
			p := filepath.Join(t.TempDir(), "x")
			os.WriteFile(p, bad, 0o644)
			verify := verifyPack
			if path == idx {
				verify = verifyIndex
			}
			if err := verify(p, sum); !errors.Is(err, ErrDamagedPack) {
				t.Errorf("%s with byte %d flipped: %v", filepath.Base(path), at, err)
			}
		}
	}
}

// Default branch change: a version bump with no ref rows, which resets
// HEAD on every cache's next sync.
func TestSyncFollowsTheDefaultBranch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/trunk")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	wr.do(func(w *Write) {
		if _, err := e.refs.SetDefaultBranch(context.Background(), w.Lease(), "trunk"); err != nil {
			t.Fatal(err)
		}
	})
	sync1(t, b, wr.repo)
	if head := plain(t, dirOf(b, wr.repo), "", "symbolic-ref", "HEAD"); head != "refs/heads/trunk" {
		t.Fatalf("HEAD = %s", head)
	}
}

func TestSyncRefusesADeletedRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	if err := e.refs.MarkDeleted(context.Background(), wr.repo); err != nil {
		t.Fatal(err)
	}
	b := e.server(t, "b", serverOpts{})
	if _, err := b.m.Open(context.Background(), wr.repo); !errors.Is(err, refstore.ErrRepoDeleted) {
		t.Fatalf("open of a deleted repo: %v", err)
	}
}

// Eviction: only caches with no requests using them and no lease held
// here are deleted, least recently used first, until the budget fits.
func TestEvictionSparesCachesInUse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	other := e.newRepo(t)
	third := e.newRepo(t)
	b := e.server(t, "b", serverOpts{budget: 1})
	ctx := context.Background()

	h, err := b.m.Open(ctx, wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.Sync(ctx, other); err != nil {
		t.Fatal(err)
	}
	w := b.begin(t, third)
	evicted, err := b.m.Evict(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(evicted) != 1 || evicted[0] != other {
		t.Fatalf("evicted %v, want only the idle %s", evicted, other)
	}
	if n, _ := b.m.InUse(wr.repo); n != 1 {
		t.Fatalf("in-use count %d", n)
	}
	if _, err := os.Stat(h.Dir()); err != nil {
		t.Fatalf("an open cache lost its folder: %v", err)
	}
	h.Close()
	end(t, w)
	evicted, _ = b.m.Evict(ctx)
	if len(evicted) != 2 {
		t.Fatalf("evicted %v after the users left", evicted)
	}
	// An evicted cache cold-fills on its next use.
	if res := sync1(t, b, wr.repo); !res.Full {
		t.Fatalf("sync after eviction %+v", res)
	}
	e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
}

// A read during one of this server's writes does not sync the cache: the
// writer keeps it current.
func TestReadsDoNotSyncUnderAWriter(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	main := wr.set("refs/heads/main")["refs/heads/main"]
	w := wr.s.begin(t, wr.repo)
	defer end(t, w)
	// Move the truth behind the writer's back; a read sync would apply it.
	if _, err := e.refs.Commit(context.Background(), refstore.CommitRequest{Lease: w.Lease(),
		Updates: []refstore.Update{{Name: "refs/heads/main", Old: main}}}); err != nil {
		t.Fatal(err)
	}
	res, err := wr.s.m.Sync(context.Background(), wr.repo)
	if err != nil || !res.Current {
		t.Fatalf("read sync under a writer: %+v %v", res, err)
	}
	if _, ok := cacheRefsOf(t, w.Dir())["refs/heads/main"]; !ok {
		t.Fatal("a read synced the writer's cache")
	}
}

// A fill downloads the repo's packs several at a time, never more than
// fillParallel (two files each), and the cache it fills reads every ref.
func TestAFillDownloadsPacksInParallel(t *testing.T) {
	e := newEnv(t)
	wr := e.writer(t)
	refs := []string{"refs/heads/a", "refs/heads/b", "refs/heads/c", "refs/heads/d", "refs/heads/e", "refs/heads/f"}
	want := wr.set(refs...) // a transaction, so a pack, for each
	var (
		mu            sync.Mutex
		inFlight, top int
	)
	e.objs.BeforeGet(func(string) {
		mu.Lock()
		inFlight++
		top = max(top, inFlight)
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
	})
	defer e.objs.BeforeGet(nil)
	b := e.server(t, "b", serverOpts{})
	v := openRead(t, b, wr.repo)
	got := cacheRefsOf(t, v.Dir())
	for _, r := range refs {
		if got[r] != want[r] {
			t.Errorf("the filled cache has %s at %q, want %s", r, got[r], want[r])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if top < 3 || top > 2*fillParallel {
		t.Fatalf("the fill ran %d downloads at once, want 3 to %d", top, 2*fillParallel)
	}
}

// A pack's .pack and .idx download at once: each waits in the bucket
// until the other has started, which one file after the other never
// does.
func TestAFillDownloadsAPacksTwoFilesTogether(t *testing.T) {
	e := newEnv(t)
	wr := e.writer(t)
	want := wr.set("refs/heads/main")
	var (
		mu      sync.Mutex
		started = map[string]chan struct{}{}
		begun   = map[string]int{}
		alone   []string
	)
	e.objs.BeforeGet(func(key string) {
		ext := filepath.Ext(key)
		if ext != ".pack" && ext != ".idx" {
			return
		}
		file := strings.TrimSuffix(key, ext)
		mu.Lock()
		ch, ok := started[file]
		if !ok {
			ch = make(chan struct{})
			started[file] = ch
		}
		if begun[file]++; begun[file] == 2 {
			close(ch)
		}
		mu.Unlock()
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			mu.Lock()
			alone = append(alone, key)
			mu.Unlock()
		}
	})
	defer e.objs.BeforeGet(nil)
	b := e.server(t, "b", serverOpts{})
	v := openRead(t, b, wr.repo)
	if got := cacheRefsOf(t, v.Dir())["refs/heads/main"]; got != want["refs/heads/main"] {
		t.Fatalf("the filled cache has main at %q, want %s", got, want["refs/heads/main"])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(started) == 0 {
		t.Fatal("the fill downloaded no pack")
	}
	if len(alone) > 0 {
		t.Fatalf("these downloads ran without their pack's other file: %v", alone)
	}
}

// cutBoth cuts every download of a repo's .pack and .idx in half, the
// .idx at once and the .pack a moment later, as one bucket blip ending
// both transfers early would.
type cutBoth struct {
	objstore.Store
	repo string
}

func (c cutBoth) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := c.Store.Get(ctx, key)
	if err != nil || !strings.HasPrefix(key, "repos/"+c.repo+"/") {
		return rc, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(key, ".pack") {
		time.Sleep(50 * time.Millisecond)
	}
	return io.NopCloser(bytes.NewReader(b[:len(b)/2])), nil
}

// When a cut ends both of a pack's transfers and the .idx fails first,
// the fill still answers with the .pack's error, a cut transfer, as when
// the .idx downloaded second: not an index damaged by the same cut, which
// the checks would count against the repo.
func TestACutOfBothFilesIsAShortDownload(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	ctx := context.Background()
	sn, err := e.refs.Snapshot(ctx, wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := sn.LivePacks(ctx)
	sn.Close(ctx)
	if err != nil || len(packs) == 0 {
		t.Fatalf("live packs %v, %v", packs, err)
	}
	dir := t.TempDir()
	p := packs[0]
	err = fetchPack(ctx, cutBoth{Store: e.objs, repo: wr.repo}, wr.repo, p.File, p.Bytes, dir)
	if !errors.Is(err, errShortDownload) || errors.Is(err, ErrDamagedPack) {
		t.Fatalf("both files cut: %v, want a short download", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the failed fetch left %v", left)
	}
}
