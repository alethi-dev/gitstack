package repocache

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// graphBehind is measure's graphBehind for the cache at dir.
func graphBehind(t *testing.T, dir string) bool {
	t.Helper()
	size, err := measure(dir)
	if err != nil {
		t.Fatal(err)
	}
	return size.graphBehind
}

// EvictJob's pass writes a warm cache's commit-graph, which git verifies;
// a pass with nothing new leaves it alone, and new objects make the next
// pass add a layer for their commits.
func TestEvictPassWritesTheCommitGraph(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic")
	b := e.server(t, "b", serverOpts{})
	ctx := context.Background()
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	if !graphBehind(t, dir) {
		t.Fatal("a filled cache with no commit-graph is not behind")
	}

	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "--git-dir", dir, "commit-graph", "verify").CombinedOutput(); err != nil {
		t.Fatalf("commit-graph verify: %v\n%s", err, out)
	}
	if graphBehind(t, dir) {
		t.Fatal("the graph is behind right after the pass wrote it")
	}
	chain := filepath.Join(dir, "objects", "info", "commit-graphs", "commit-graph-chain")
	before, err := os.ReadFile(chain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(chain); string(again) != string(before) {
		t.Fatal("a pass with nothing new rewrote the graph")
	}

	wr.set("refs/heads/next") // a new commit, so the sync downloads a pack
	sync1(t, b, wr.repo)
	if !graphBehind(t, dir) {
		t.Fatal("a sync's new pack left the graph current")
	}
	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(chain); string(after) == string(before) {
		t.Fatal("the pass added no layer for the new commits")
	}
	if out, err := exec.Command("git", "--git-dir", dir, "commit-graph", "verify").CombinedOutput(); err != nil {
		t.Fatalf("commit-graph verify after a new layer: %v\n%s", err, out)
	}
	e.wantMatch(t, wr.repo, dir)
}

// A cold cache (no state file: its fill has not finished) gets no graph
// from the pass; its fill's refs come last.
func TestEvictPassLeavesAColdCacheGraphless(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	if err := os.Remove(filepath.Join(dir, stateFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.m.Evict(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "objects", "info", "commit-graphs")); !os.IsNotExist(err) {
		t.Fatalf("a cold cache got a commit-graph: %v", err)
	}
}

// A full sync wakes EvictJob, so a fresh fill gets its commit-graph now;
// a sync that finds the cache current does not.
func TestFillWakesTheEvictJob(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	wake := b.m.EvictJob().Wake
	if res := sync1(t, b, wr.repo); !res.Full {
		t.Fatalf("the first sync = %+v, want a fill", res)
	}
	select {
	case <-wake:
	default:
		t.Fatal("a fill did not wake the job")
	}
	sync1(t, b, wr.repo)
	select {
	case <-wake:
		t.Fatal("a current cache's sync woke the job")
	default:
	}
}

// New objects with no new commit leave git's graph files as they were, so
// the cache remembers what the last write covered: a pass after a blob
// alone runs git once, and the next pass runs nothing.
func TestGraphWriteSettlesOnObjectsWithNoCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	ctx := context.Background()
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	if _, err := b.m.Evict(ctx); err != nil {
		t.Fatal(err)
	}
	// A blob of its own, as a loose object dated after the graph (some
	// filesystems keep coarse times).
	hash := exec.Command("git", "--git-dir", dir, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(t.Name() + " " + time.Now().String())
	out, err := hash.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	oid := strings.TrimSpace(string(out))
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "objects", oid[:2], oid[2:]), later, later); err != nil {
		t.Fatal(err)
	}
	size, err := measure(dir)
	if err != nil || !size.graphBehind {
		t.Fatalf("measure after a new blob = %+v, %v; want the graph behind", size, err)
	}
	if ran, err := b.m.writeGraph(ctx, wr.repo, size.newestObj); err != nil || !ran {
		t.Fatalf("the first write = %v, %v; want it run", ran, err)
	}
	if ran, err := b.m.writeGraph(ctx, wr.repo, size.newestObj); err != nil || ran {
		t.Fatalf("a second write for the same objects = %v, %v; want it skipped", ran, err)
	}
}
