package repocache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// openRead opens repo's read view on s, as the read paths do.
func openRead(t *testing.T, s *server, repo string) repolock.View {
	t.Helper()
	v, err := NewLocker(s.m).OpenRead(context.Background(), repolock.Repo{ID: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	return v
}

// mainIn reads main in the bare repo at dir.
func mainIn(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(plain(t, dir, "", "rev-parse", "refs/heads/main"))
}

// A read view is the repo's cache synced to the truth: a write another
// server committed just before is in it, and HEAD names the truth's
// default branch.
func TestOpenReadSyncsTheCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	v := openRead(t, b, wr.repo)
	if v.Dir() != dirOf(b, wr.repo) {
		t.Fatalf("Dir = %s, want the cache %s", v.Dir(), dirOf(b, wr.repo))
	}
	v.Close()
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	v = openRead(t, b, wr.repo)
	if got := mainIn(t, v.Dir()); got != moved {
		t.Fatalf("main in the read view = %s, want %s, committed before the read", got, moved)
	}
	if head := strings.TrimSpace(plain(t, v.Dir(), "", "symbolic-ref", "HEAD")); head != "refs/heads/main" {
		t.Errorf("HEAD = %s", head)
	}
}

// A deleted repo, a purged one and one the truth never stored read as
// gone, as their writes are.
func TestOpenReadOfAGoneRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	openRead(t, b, wr.repo).Close()
	ctx := context.Background()
	if err := e.refs.MarkDeleted(ctx, wr.repo); err != nil {
		t.Fatal(err)
	}
	l := NewLocker(b.m)
	if _, err := l.OpenRead(ctx, repolock.Repo{ID: wr.repo}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a read of a deleted repo = %v, want ErrRepoGone", err)
	}
	if _, err := os.Stat(dirOf(b, wr.repo)); !os.IsNotExist(err) {
		t.Errorf("the deleted repo's cache is still here: %v", err)
	}
	if err := e.refs.Purge(ctx, wr.repo, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := l.OpenRead(ctx, repolock.Repo{ID: wr.repo}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a read of a purged repo = %v, want ErrRepoGone", err)
	}
	if _, err := l.OpenRead(ctx, repolock.Repo{ID: "01NEVERSTORED0000000000000"}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a read of a repo never stored = %v, want ErrRepoGone", err)
	}
}

// A running server's cache that lost packs passes its syncs for current
// (it checks its packs once per process). A read that then fails
// recovers: the view syncs the cache in full and the read runs once more,
// and finds what it needs. A failure with the cache whole (a revision
// that does not exist) is the repo's answer and is not retried.
func TestOpenReadRecoversACacheThatLostPacks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	main := wr.set("refs/heads/main")["refs/heads/main"]
	b := e.server(t, "b", serverOpts{})
	v := openRead(t, b, wr.repo)
	ctx := context.Background()
	if v.Recover(ctx, errors.New("unknown revision")) {
		t.Fatal("a whole cache recovered from a plain failure")
	}
	v.Close()

	losePacks(t, dirOf(b, wr.repo), ".pack", ".idx")
	v = openRead(t, b, wr.repo)
	read := func() error {
		r := finish(t, gitAt(v.Dir(), "cat-file", "-e", main+"^{tree}"), "")
		if r.code != 0 {
			return errors.New("cat-file: " + r.err)
		}
		return nil
	}
	err := read()
	if err == nil {
		t.Fatal("the cache that lost its packs still had main's tree")
	}
	if !v.Recover(ctx, err) {
		t.Fatalf("the view did not recover from %v", err)
	}
	if err := read(); err != nil {
		t.Fatalf("the retried read: %v", err)
	}
	if v.Recover(ctx, errors.New("again")) {
		t.Error("a view recovered twice")
	}
	if !strings.Contains(b.log.String(), "syncing it in full") {
		t.Errorf("no warning logged:\n%s", b.log.String())
	}
}

// A read that reports a missing object itself (ErrMissingObject) is
// retried on a cache synced in full even when no pack is missing.
func TestOpenReadRecoversAMissingObject(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	v := openRead(t, b, wr.repo)
	if !v.Recover(context.Background(), ErrMissingObject) {
		t.Fatal("the view did not recover from ErrMissingObject")
	}
}

// A read that finds the cache lacking an object recovers, and the read
// run once more succeeds. The cache here lost the pack of main's first
// commit, and its state file names no packs (written before the state
// recorded them), so neither the sync nor Recover's pack check can see
// the loss; only the read's ErrMissingObject can.
func TestOpenReadRetriesAMissingObject(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	sync1(t, b, wr.repo)
	dir := dirOf(b, wr.repo)
	first, _ := filepath.Glob(filepath.Join(dir, "objects", "pack", "pack-*"))
	e.moveMain(t, wr.s, wr.repo, "second")
	sync1(t, b, wr.repo)
	for _, p := range first {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	st := diskStateOf(t, dir)
	if err := (&cache{dir: dir}).writeState(diskState{Version: st.Version}); err != nil {
		t.Fatal(err)
	}

	v := openRead(t, b, wr.repo)
	read := func() error {
		clone := filepath.Join(t.TempDir(), "clone.git")
		r := finish(t, gitAt("", "clone", "--no-local", "--quiet", "--mirror", v.Dir(), clone), "")
		if r.code != 0 && MissingObject(r.err) {
			return fmt.Errorf("%w: %s", ErrMissingObject, r.err)
		}
		if r.code != 0 {
			return fmt.Errorf("clone: %s", r.err)
		}
		return nil
	}
	err := read()
	if !errors.Is(err, ErrMissingObject) {
		t.Fatalf("the first read = %v, want ErrMissingObject", err)
	}
	if !v.Recover(context.Background(), err) {
		t.Fatalf("the view did not recover from %v", err)
	}
	if err := read(); err != nil {
		t.Fatalf("the retried read: %v", err)
	}
	plain(t, dir, "", "fsck", "--connectivity-only", "--no-dangling", "--no-progress")
}

// A cache is never evicted under a read: an eviction while a view is
// open passes the cache over, and evicts it once the view is closed.
func TestEvictPassesOverAnOpenReadView(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{budget: 1})
	v := openRead(t, b, wr.repo)
	ctx := context.Background()
	if evicted, err := b.m.Evict(ctx); err != nil || len(evicted) != 0 {
		t.Fatalf("Evict under a read = %v, %v", evicted, err)
	}
	if _, err := os.Stat(filepath.Join(v.Dir(), "objects")); err != nil {
		t.Fatalf("the cache under the read is gone: %v", err)
	}
	v.Close()
	if evicted, err := b.m.Evict(ctx); err != nil || len(evicted) != 1 {
		t.Fatalf("Evict after the read = %v, %v", evicted, err)
	}
}

// A read on the server that is writing the repo does not sync (the write
// keeps the cache) and does not wait for the write: it sees the refs the
// write committed so far, never one the truth has not taken. A read on
// another server meanwhile syncs from the truth and sees the same.
func TestOpenReadDuringAWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	w := wr.s.begin(t, wr.repo)
	old := cacheRefsOf(t, w.Dir())["refs/heads/main"]
	c := commitIn(t, w.Dir(), old, map[string]string{"during": "x"}, "during the write")
	wr.s.must(t, w, "", "update-ref", "refs/heads/main", c, old)

	done := make(chan string)
	go func() {
		v, err := NewLocker(wr.s.m).OpenRead(context.Background(), repolock.Repo{ID: wr.repo})
		if err != nil {
			t.Error(err)
			close(done)
			return
		}
		defer v.Close()
		done <- mainIn(t, v.Dir())
	}()
	select {
	case got := <-done:
		if got != c {
			t.Errorf("a read on the writing server saw main %s, want the committed %s", got, c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a read waited for the write")
	}
	other := e.server(t, "other", serverOpts{})
	if got := mainIn(t, openRead(t, other, wr.repo).Dir()); got != c {
		t.Errorf("a read on another server saw main %s, want %s", got, c)
	}
	end(t, w)
}

// A read whose sync finds a ref locked (a git of a write that lost its
// lease here still holds it) syncs once more after a pause, and gets the
// truth once the lock is gone. A lock that stays fails the read.
func TestOpenReadRetriesALockedRef(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	openRead(t, b, wr.repo).Close()
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	lock := filepath.Join(dirOf(b, wr.repo), "refs", "heads", "main.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(refLockedPause / 2)
		os.Remove(lock)
	}()
	if got := mainIn(t, openRead(t, b, wr.repo).Dir()); got != moved {
		t.Fatalf("main = %s, want %s", got, moved)
	}

	third := e.moveMain(t, wr.s, wr.repo, "third")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(lock)
	if v, err := NewLocker(b.m).OpenRead(context.Background(), repolock.Repo{ID: wr.repo}); err == nil {
		v.Close()
		t.Fatalf("a read synced past a ref locked for good (main %s)", third)
	} else if !refLocked(err) {
		t.Fatalf("err = %v, want the locked ref", err)
	}
}

func TestDFConflict(t *testing.T) {
	for _, tc := range []struct {
		deletes, updates []string
		want             bool
	}{
		{nil, []string{"refs/heads/a 1"}, false},
		{[]string{"refs/heads/a"}, []string{"refs/heads/b 1"}, false},
		{[]string{"refs/heads/a"}, []string{"refs/heads/a/b 1"}, true},
		{[]string{"refs/heads/a/b"}, []string{"refs/heads/a 1"}, true},
		{[]string{"refs/heads/ab"}, []string{"refs/heads/a/b 1"}, false},
		{[]string{"refs/heads/a/b/c"}, []string{"refs/heads/a 1"}, true},
	} {
		if got := dfConflict(tc.deletes, tc.updates); got != tc.want {
			t.Errorf("dfConflict(%v, %v) = %v, want %v", tc.deletes, tc.updates, got, tc.want)
		}
	}
}
