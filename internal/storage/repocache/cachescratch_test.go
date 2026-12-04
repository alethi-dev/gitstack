package repocache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/scratch"
)

// Stale git scratch in an idle cache is swept; a cache in use keeps its
// scratch until it is idle, and fresh scratch stays.
func TestSweepScratchOnlyInIdleCaches(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	old := time.Now().Add(-2 * ScratchMinAge)
	quarantine := filepath.Join(dir, "objects", "tmp_objdir-incoming-abc123")
	tmpPack := filepath.Join(dir, "objects", "pack", "tmp_pack_XyZ123")
	fresh := filepath.Join(dir, "objects", "pack", "tmp_idx_Fresh1")
	if err := os.MkdirAll(filepath.Join(quarantine, "pack"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(quarantine, "pack", "p.pack"), tmpPack, fresh} {
		if err := os.WriteFile(f, []byte("scratch"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(quarantine, "pack", "p.pack"), filepath.Join(quarantine, "pack"), quarantine, tmpPack} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	h, err := b.m.Open(ctx, wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := b.m.SweepScratch(ctx, time.Now(), ScratchMinAge); n != 0 {
		t.Fatalf("swept %d entries from a cache in use", n)
	}
	h.Close()
	w := b.begin(t, wr.repo)
	if n, _ := b.m.SweepScratch(ctx, time.Now(), ScratchMinAge); n != 0 {
		t.Fatalf("swept %d entries from a cache under a write", n)
	}
	end(t, w)

	n, freed := b.m.SweepScratch(ctx, time.Now(), ScratchMinAge)
	if n != 2 || freed == 0 {
		t.Fatalf("swept %d entries, %d bytes; want the quarantine and the temporary pack", n, freed)
	}
	for _, p := range []string{quarantine, tmpPack} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is still there: %v", p, err)
		}
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh scratch was swept: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(b.m.opts.Root, trashPrefix+"*")); len(left) != 0 {
		t.Fatalf("the sweep left its trash: %v", left)
	}
	e.wantMatch(t, wr.repo, dir)
	if fsck := finish(t, gitAt(dir, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"), ""); fsck.code != 0 {
		t.Fatalf("the cache is not whole after the sweep: %s", fsck.err)
	}
}

// The jobs' shape: both run on every server over its own caches, at start
// and then on their intervals.
func TestCacheJobs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	b := e.server(t, "b", serverOpts{budget: 1})
	ev, sw := b.m.EvictJob(), b.m.ScratchJob()
	if ev.Name != "storage-cache-evict" || ev.Interval != EvictEvery || !ev.Immediate || ev.Scope != jobs.PerServer {
		t.Fatalf("eviction job %+v", ev)
	}
	if sw.Name != "storage-cache-scratch-sweep" || sw.Interval != ScratchSweepEvery || !sw.Immediate || sw.Scope != jobs.PerServer {
		t.Fatalf("scratch job %+v", sw)
	}
}

// An entry that went between the sweep's listing and its lock (another
// sweep, or git itself) is skipped quietly, and the others still move.
func TestSetAsideSkipsAVanishedEntry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	gone := filepath.Join(dir, "objects", "pack", "tmp_pack_Gone12")
	kept := filepath.Join(dir, "objects", "pack", "tmp_pack_Kept12")
	for _, f := range []string{gone, kept} {
		if err := os.WriteFile(f, []byte("scratch"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entries := scratch.RepoScratch(dir)
	if len(entries) != 2 {
		t.Fatalf("scratch %v", entries)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	trash, moved, err := b.m.setAside(wr.repo, entries)
	if err != nil || trash == "" || len(moved) != 1 || moved[0].Path != kept {
		t.Fatalf("setAside = %q, %v, %v; want only the kept entry, no error", trash, moved, err)
	}
	os.RemoveAll(trash)
}

// A commit-graph lock left by a git killed while the server ran blocks
// every later graph write. The sweep removes it once it is old and the
// cache idle, and leaves a fresh lock and a cache in use alone.
func TestSweepClearsStaleIndexLocks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	ctx := context.Background()
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	// --split writes, and locks, the chain file.
	graphLock := filepath.Join(dir, "objects", "info", "commit-graphs", "commit-graph-chain.lock")
	if err := os.MkdirAll(filepath.Dir(graphLock), 0o755); err != nil {
		t.Fatal(err)
	}
	midxLock := filepath.Join(dir, "objects", "pack", "multi-pack-index.lock")
	for _, l := range []string{graphLock, midxLock} {
		if err := os.WriteFile(l, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.m.writeGraph(ctx, wr.repo, time.Now()); err == nil {
		t.Fatal("the commit-graph was written past a lock")
	}
	old := time.Now().Add(-2 * ScratchMinAge)
	if err := os.Chtimes(graphLock, old, old); err != nil {
		t.Fatal(err)
	}
	h, err := b.m.Open(ctx, wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	b.m.SweepScratch(ctx, time.Now(), ScratchMinAge)
	if _, err := os.Stat(graphLock); err != nil {
		t.Fatalf("the lock of a cache in use was removed: %v", err)
	}
	h.Close()
	if n, _ := b.m.SweepScratch(ctx, time.Now(), ScratchMinAge); n != 1 {
		t.Fatalf("swept %d entries, want the stale lock", n)
	}
	if _, err := os.Stat(graphLock); !os.IsNotExist(err) {
		t.Fatalf("the stale lock is still there: %v", err)
	}
	if _, err := os.Stat(midxLock); err != nil {
		t.Fatalf("a fresh lock was removed: %v", err)
	}
	if ran, err := b.m.writeGraph(ctx, wr.repo, time.Now().Add(time.Second)); !ran || err != nil {
		t.Fatalf("writeGraph after the sweep = %v, %v", ran, err)
	}
}
