package repocache

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// The Locker's tests drive repolock's contract (Dir, Context, End), the
// way the operations in gitserver/local use it once the flip installs it.

func acquire(t *testing.T, l *Locker, repo string) repolock.Write {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	w, err := l.Acquire(ctx, repolock.Repo{ID: repo, Bare: "/the/volume/is/not/used"})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// gitUnder runs git in w's folder under w's context, as an operation does.
func gitUnder(t *testing.T, w repolock.Write, args ...string) result {
	t.Helper()
	cmd := gitcmd.Command(w.Context(context.Background()), gitcmd.Options{GitDir: w.Dir(), Env: ident}, args...)
	return finish(t, cmd, "")
}

func mustUnder(t *testing.T, w repolock.Write, args ...string) {
	t.Helper()
	if r := gitUnder(t, w, args...); r.code != 0 {
		t.Fatalf("git %v: exit %d\n%s", args, r.code, r.err)
	}
}

func endOK(t *testing.T, w repolock.Write) {
	t.Helper()
	if err := w.End(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func endLost(t *testing.T, w repolock.Write) {
	t.Helper()
	err := w.End(context.Background())
	if !errors.Is(err, repolock.ErrLost) || !errors.Is(err, refstore.ErrLeaseLost) {
		t.Fatalf("End = %v, want a lost lease reported", err)
	}
	if err := w.End(context.Background()); err != nil {
		t.Fatalf("a second End = %v, want a no-op", err)
	}
}

// Two servers on one database take turns: the second waits for the
// first's End, then starts from what the first committed.
func TestLockerSerializesTwoServers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	la := NewLocker(e.server(t, "a", serverOpts{}).m)
	lb := NewLocker(e.server(t, "b", serverOpts{}).m)
	repo := e.newRepo(t)

	wa := acquire(t, la, repo)
	type acquired struct {
		w   repolock.Write
		err error
	}
	got := make(chan acquired, 1)
	go func() {
		w, err := lb.Acquire(context.Background(), repolock.Repo{ID: repo})
		got <- acquired{w, err}
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case <-got:
		t.Fatal("server b took the lock while server a held it")
	default:
	}
	c := commitIn(t, wa.Dir(), "", map[string]string{"a": "a"}, "from a")
	mustUnder(t, wa, "update-ref", "refs/heads/main", c)
	endOK(t, wa)

	b := <-got
	if b.err != nil {
		t.Fatal(b.err)
	}
	wb := b.w
	defer endOK(t, wb)
	if wb.Dir() == wa.Dir() {
		t.Fatal("two servers share a cache folder")
	}
	if head := cacheRefsOf(t, wb.Dir())["refs/heads/main"]; head != c {
		t.Fatalf("server b's cache has main at %q, want a's commit %s", head, c)
	}
	c2 := commitIn(t, wb.Dir(), c, map[string]string{"b": "b"}, "from b")
	mustUnder(t, wb, "update-ref", "refs/heads/main", c2, c)
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c2 {
		t.Fatalf("main = %s, want b's commit", refs["refs/heads/main"])
	}
}

// A holder that dies (no more renewals, never an End) holds the repo only
// until its lease expires; then another server takes over, and the dead
// holder's next git command fails to start.
func TestLockerTakesOverFromADeadHolder(t *testing.T) {
	// Not parallel: it times a short lease.
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{ttl: time.Second, renew: 200 * time.Millisecond})
	lb := NewLocker(e.server(t, "b", serverOpts{}).m)
	repo := e.newRepo(t)

	wa := acquire(t, NewLocker(a.m), repo)
	wa.(*leasedWrite).w.stopRenewing() // the process dies
	start := time.Now()
	wb := acquire(t, lb, repo)
	if waited := time.Since(start); waited < 500*time.Millisecond {
		t.Fatalf("server b took the lease after %s, before a's expired", waited)
	}
	c := commitIn(t, wb.Dir(), "", map[string]string{"b": "b"}, "from b")
	mustUnder(t, wb, "update-ref", "refs/heads/main", c)
	endOK(t, wb)

	stale := commitIn(t, wa.Dir(), "", map[string]string{"a": "a"}, "from a")
	if r := gitUnder(t, wa, "update-ref", "refs/heads/main", stale); r.code == 0 || !strings.Contains(r.err, "lease lost") {
		t.Fatalf("the dead holder's git command after the takeover: exit %d\n%s", r.code, r.err)
	}
	endLost(t, wa)
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c {
		t.Fatalf("main = %s, want the new holder's commit", refs["refs/heads/main"])
	}
}

// A lease taken over in the middle of an operation, before the holder
// notices: its next ref change is refused by the fencing check, and End
// reports the loss. A holder that writes nothing after the loss still
// hears of it from End.
func TestLockerLostLeaseMidOperation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := NewLocker(e.server(t, "a", serverOpts{renew: time.Hour}).m)
	ctx := context.Background()
	steal := func(w repolock.Write) {
		t.Helper()
		lease := w.(*leasedWrite).w.Lease()
		if err := e.refs.ReleaseLease(ctx, lease); err != nil {
			t.Fatal(err)
		}
		if _, err := e.refs.AcquireLease(ctx, lease.RepoID, "thief", time.Minute); err != nil {
			t.Fatal(err)
		}
	}

	repo := e.newRepo(t)
	w := acquire(t, l, repo)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	mustUnder(t, w, "update-ref", "refs/heads/main", c1)
	steal(w)
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	if r := gitUnder(t, w, "update-ref", "refs/heads/main", c2, c1); !hookRefused(r) {
		t.Fatalf("update after the takeover: exit %d, want a hook refusal\n%s", r.code, r.err)
	}
	endLost(t, w)
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c1 {
		t.Fatalf("main = %s, want the commit made before the loss", refs["refs/heads/main"])
	}

	quiet := e.newRepo(t)
	w = acquire(t, l, quiet)
	steal(w)
	endLost(t, w)
}

// Postgres going away: a held lease cannot be renewed, so it counts as
// lost once its TTL passes and End reports it; a new Acquire fails with
// Postgres's error, not a deleted repo, and does not hang.
func TestLockerPostgresDown(t *testing.T) {
	// Not parallel: it times a short lease.
	e := newEnv(t)
	own, err := refstore.Open(context.Background(), pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	l := NewLocker(e.server(t, "a", serverOpts{refs: own, ttl: time.Second, renew: 200 * time.Millisecond}).m)
	repo := e.newRepo(t)
	w := acquire(t, l, repo)
	own.Close()
	time.Sleep(1200 * time.Millisecond)
	c := commitIn(t, w.Dir(), "", map[string]string{"a": "a"}, "after the outage")
	if r := gitUnder(t, w, "update-ref", "refs/heads/main", c); r.code == 0 || !strings.Contains(r.err, "lease lost") {
		t.Fatalf("a git command under a lease Postgres could not renew: exit %d\n%s", r.code, r.err)
	}
	endLost(t, w)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = l.Acquire(ctx, repolock.Repo{ID: repo})
	if err == nil || errors.Is(err, repolock.ErrRepoGone) || ctx.Err() != nil {
		t.Fatalf("Acquire with Postgres down = %v (ctx %v), want Postgres's error at once", err, ctx.Err())
	}
}

// A deleted repo, a purged one and one Postgres never heard of cannot be
// written: Acquire refuses each as gone.
func TestLockerRefusesAGoneRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	l := NewLocker(s.m)
	ctx := context.Background()

	deleted := e.newRepo(t)
	e.markDeleted(t, deleted)
	purged := e.newRepo(t)
	e.markDeleted(t, purged)
	if _, err := s.m.Purge(ctx, purged, purgeNow); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"deleted": deleted, "purged": purged, "unknown": ulid.Make().String()} {
		if _, err := l.Acquire(ctx, repolock.Repo{ID: id}); !errors.Is(err, repolock.ErrRepoGone) {
			t.Errorf("%s repo: Acquire = %v, want ErrRepoGone", name, err)
		}
	}
	if _, err := l.Acquire(ctx, repolock.Repo{Bare: "/a/volume/path"}); err == nil {
		t.Error("Acquire took a repo with no id")
	}
}

// A write whose lease was taken over and which has not ended stops
// holding this server's line: once it knows the lease is lost (its next
// renewal), the write behind it leaves the line and takes the lease from
// Postgres, though the first is still running. Both end, the line is
// gone, and the first one's End reports the loss.
func TestLockerLineDoesNotWaitOnALostHead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{renew: 100 * time.Millisecond})
	l := NewLocker(s.m)
	repo := e.newRepo(t)
	ctx := context.Background()

	w1 := acquire(t, l, repo)
	lease := w1.(*leasedWrite).w.Lease()
	if err := e.refs.ReleaseLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	thief, err := e.refs.AcquireLease(ctx, repo, "thief", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.refs.ReleaseLease(ctx, thief); err != nil {
		t.Fatal(err)
	}

	wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	w2, err := l.Acquire(wctx, repolock.Repo{ID: repo})
	if err != nil {
		t.Fatalf("the write behind a lost head: %v", err)
	}
	if waited := time.Since(start); waited < queueCheck/2 {
		t.Fatalf("w2 began after %s, without waiting in line", waited)
	}
	c := commitIn(t, w2.Dir(), "", map[string]string{"b": "b"}, "behind the lost head")
	mustUnder(t, w2, "update-ref", "refs/heads/main", c)
	endOK(t, w2)
	endLost(t, w1)
	s.m.mu.Lock()
	left := len(s.m.queues)
	s.m.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d lines left after both writes ended", left)
	}
}

// The hooks of a git command run under a write rejoin that write by the
// token the command carried, in the same cache: they get its folder and
// lease, their End releases nothing, and a token they cannot match (none
// live, another folder, an ended write) is refused.
func TestLockerHookReuseByToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := NewLocker(e.server(t, "a", serverOpts{}).m)
	repo := e.newRepo(t)
	ctx := context.Background()
	w := acquire(t, l, repo)
	token := gitcmd.LeaseFrom(w.Context(ctx)).Token()

	hw, err := l.ForHook(token, w.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if hw.Dir() != w.Dir() || gitcmd.LeaseFrom(hw.Context(ctx)).Token() != token {
		t.Fatal("the hook's write is not the operation's")
	}
	c := commitIn(t, hw.Dir(), "", map[string]string{"h": "h"}, "from a hook")
	mustUnder(t, hw, "update-ref", "refs/heads/main", c)
	endOK(t, hw)
	// The hook's End left the operation's lease alone.
	if live, err := e.refs.LeaseLive(ctx, w.(*leasedWrite).w.Lease()); err != nil || !live {
		t.Fatalf("lease live after the hook's End = %v, %v", live, err)
	}
	c2 := commitIn(t, w.Dir(), c, map[string]string{"o": "o"}, "from the operation")
	mustUnder(t, w, "update-ref", "refs/heads/main", c2, c)

	other := acquire(t, l, e.newRepo(t))
	defer endOK(t, other)
	for name, try := range map[string]func() (repolock.Write, error){
		"unknown token":  func() (repolock.Write, error) { return l.ForHook("not-a-token", w.Dir()) },
		"no token":       func() (repolock.Write, error) { return l.ForHook("", w.Dir()) },
		"another folder": func() (repolock.Write, error) { return l.ForHook(token, other.Dir()) },
	} {
		if _, err := try(); !errors.Is(err, repolock.ErrNoWrite) {
			t.Errorf("%s: ForHook = %v, want ErrNoWrite", name, err)
		}
	}
	endOK(t, w)
	if _, err := l.ForHook(token, w.Dir()); !errors.Is(err, repolock.ErrNoWrite) {
		t.Errorf("ended write: ForHook = %v, want ErrNoWrite", err)
	}
}

// A repo marked deleted refuses its next read, and the cache here goes
// with it instead of waiting for the purge.
func TestADeletedRepoDropsItsCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	e.seedMain(t, s, repo)
	dir := dirOf(s, repo)
	if err := e.refs.MarkDeleted(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.Open(context.Background(), repo); !errors.Is(err, refstore.ErrRepoDeleted) {
		t.Fatalf("a read of a deleted repo = %v, want ErrRepoDeleted", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the deleted repo's cache is still here: %v", err)
	}
}

// Locker.Remove: a repo the truth never stored is the volume's
// (repolock.ErrNotKept); one marked deleted or purged is already gone.
func TestLockerRemove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := NewLocker(e.server(t, "a", serverOpts{}).m)
	ctx := context.Background()
	if err := l.Remove(ctx, repolock.Repo{ID: ulid.Make().String()}); !errors.Is(err, repolock.ErrNotKept) {
		t.Fatalf("Remove of a repo never stored = %v, want ErrNotKept", err)
	}
	repo := e.newRepo(t)
	for i := range 2 {
		if err := l.Remove(ctx, repolock.Repo{ID: repo}); err != nil {
			t.Fatalf("Remove #%d = %v", i+1, err)
		}
	}
	if err := e.refs.Purge(ctx, repo, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := l.Remove(ctx, repolock.Repo{ID: repo}); err != nil {
		t.Fatalf("Remove of a purged repo = %v", err)
	}
}

// Version is the truth's version, which a committed write moves; it is
// not settled while this server holds a write on the repo, whose reads
// may lag the truth.
func TestLockerVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	b := e.server(t, "b", serverOpts{})
	l := NewLocker(b.m)
	ctx := context.Background()
	repo := repolock.Repo{ID: wr.repo}
	v1, settled, err := l.Version(ctx, repo)
	if err != nil || !settled || v1 == 0 {
		t.Fatalf("Version = %d, %v, %v; want a settled version", v1, settled, err)
	}
	w := b.begin(t, wr.repo)
	if _, settled, err := l.Version(ctx, repo); err != nil || settled {
		t.Fatalf("Version during this server's write: settled %v, %v; want unsettled", settled, err)
	}
	end(t, w)
	wr.set("refs/heads/other")
	v2, settled, err := l.Version(ctx, repo)
	if err != nil || !settled || v2 <= v1 {
		t.Fatalf("Version after a commit = %d, %v, %v; want past %d and settled", v2, settled, err, v1)
	}
}
