package repocache

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// leaveLock puts a lock last touched age ago at rel in the bare repo at
// dir, as a git killed in a ref transaction leaves it.
func leaveLock(t *testing.T, dir, rel string, age time.Duration) string {
	t.Helper()
	lock := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(lock, at, at); err != nil {
		t.Fatal(err)
	}
	return lock
}

func lockGone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err != nil
}

// A read whose sync meets a lock no live git holds removes it and syncs in
// full, so one killed git does not fail every read until a restart.
func TestAReadClearsADeadRefLock(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"refs/heads/main.lock", "packed-refs.lock"} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wr := e.writer(t)
			wr.set("refs/heads/main", "refs/heads/old")
			b := e.server(t, "b", serverOpts{})
			openRead(t, b, wr.repo).Close()
			moved := e.moveMain(t, wr.s, wr.repo, "second")
			// A delete is what takes packed-refs.lock.
			wr.do(func(w *Write) { wr.s.must(t, w, "", "update-ref", "-d", "refs/heads/old") })
			lock := leaveLock(t, dirOf(b, wr.repo), rel, 2*deadLockAge)
			if got := mainIn(t, openRead(t, b, wr.repo).Dir()); got != moved {
				t.Fatalf("main = %s, want %s", got, moved)
			}
			if !lockGone(t, lock) {
				t.Fatal("the dead lock is still there")
			}
			e.wantMatch(t, wr.repo, dirOf(b, wr.repo))
		})
	}
}

// A lock left on a cache that is current fails no sync, only the write
// that moves the ref: a write clears it before it starts.
func TestAWriteClearsADeadRefLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	lock := leaveLock(t, dirOf(wr.s, wr.repo), "refs/heads/main.lock", 2*deadLockAge)
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	if !lockGone(t, lock) {
		t.Fatal("the dead lock is still there")
	}
	if got := mainIn(t, dirOf(wr.s, wr.repo)); got != moved {
		t.Fatalf("main = %s, want %s", got, moved)
	}
	e.wantMatch(t, wr.repo, dirOf(wr.s, wr.repo))
}

// A write that lost its lease no longer keeps reads from syncing, but its
// git may still run and hold a ref: its lock stays, however old, until the
// write ends.
func TestALockOfAWriteThatHasNotEndedStays(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{renew: time.Hour})
	w := b.begin(t, wr.repo)
	w.markLost(errors.New("lost for the test"))
	if err := e.refs.ReleaseLease(context.Background(), w.Lease()); err != nil {
		t.Fatal(err)
	}
	moved := e.moveMain(t, wr.s, wr.repo, "second")
	lock := leaveLock(t, dirOf(b, wr.repo), "refs/heads/main.lock", time.Hour)

	if v, err := NewLocker(b.m).OpenRead(context.Background(), repolock.Repo{ID: wr.repo}); err == nil {
		v.Close()
		t.Fatal("a read synced past the lock of a write that has not ended")
	} else if !refLocked(err) {
		t.Fatalf("err = %v, want the locked ref", err)
	}
	if lockGone(t, lock) {
		t.Fatal("the lock of a write that has not ended was removed")
	}

	end(t, w)
	if got := mainIn(t, openRead(t, b, wr.repo).Dir()); got != moved {
		t.Fatalf("main = %s after the write ended, want %s", got, moved)
	}
}
