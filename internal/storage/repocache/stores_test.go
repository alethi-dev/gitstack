package repocache

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// clean builds a store beside repo holding one commit of its own, set
// aside for a switch, and returns its id and that commit.
func (e *env) clean(t *testing.T, wr *writer) (store, main string) {
	t.Helper()
	next := &writer{t: t, s: wr.s, repo: e.newRepo(t)}
	main = next.set("refs/heads/main")["refs/heads/main"]
	if err := e.refs.StageStore(context.Background(), next.repo, time.Hour); err != nil {
		t.Fatal(err)
	}
	return next.repo, main
}

// switchTo moves repo to store under w, a write on its current one.
func (e *env) switchTo(t *testing.T, w *Write, repo, store string) {
	t.Helper()
	ctx := context.Background()
	st, err := e.refs.State(ctx, w.lease.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.refs.SwitchStore(ctx, refstore.Switch{RepoID: repo, Lease: w.lease, Version: st.Version, To: store}, nil); err != nil {
		t.Fatal(err)
	}
}

func mainAt(t *testing.T, l *Locker, repo string) string {
	t.Helper()
	v, err := l.OpenRead(context.Background(), repolock.Repo{ID: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	return cacheRefsOf(t, v.Dir())["refs/heads/main"]
}

// Two servers with warm caches of a repo both serve the new store, and
// nothing of the old one, from their first operation after the switch.
// Neither was told of it.
func TestEveryOperationFollowsASwitch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	old := wr.set("refs/heads/main")["refs/heads/main"]
	repo := repolock.Repo{ID: wr.repo}
	store, main := e.clean(t, wr)

	ops := map[string]func(t *testing.T, l *Locker){
		"read": func(t *testing.T, l *Locker) {},
		"write": func(t *testing.T, l *Locker) {
			w := acquire(t, l, wr.repo)
			defer endOK(t, w)
			if got := cacheRefsOf(t, w.Dir())["refs/heads/main"]; got != main {
				t.Errorf("a write starts from %s, want %s", got, main)
			}
		},
		"exists": func(t *testing.T, l *Locker) {
			if err := l.Exists(ctx, repo); err != nil {
				t.Error(err)
			}
		},
		"bytes": func(t *testing.T, l *Locker) {
			if n, err := l.Bytes(ctx, repo); err != nil || n == 0 {
				t.Errorf("Bytes = %d, %v", n, err)
			}
		},
		"version": func(t *testing.T, l *Locker) {
			if v, settled, err := l.Version(ctx, repo); err != nil || !settled || v == 0 {
				t.Errorf("Version = %d, %v, %v", v, settled, err)
			}
		},
	}
	lockers := map[string]*Locker{}
	for name := range ops {
		l := NewLocker(e.server(t, name, serverOpts{}).m)
		if got := mainAt(t, l, wr.repo); got != old {
			t.Fatalf("%s before the switch reads %s", name, got)
		}
		lockers[name] = l
	}

	w := wr.s.begin(t, wr.repo)
	e.switchTo(t, w, wr.repo, store)
	end(t, w)

	for name, op := range ops {
		op(t, lockers[name])
		if got := mainAt(t, lockers[name], wr.repo); got != main {
			t.Errorf("after %s, a read has main at %s, want %s", name, got, main)
		}
		dir, err := lockers[name].Dir(repo)
		if err != nil || !strings.HasSuffix(dir, store+".git") {
			t.Errorf("after %s, Dir = %s, %v", name, dir, err)
		}
		if _, err := os.Stat(strings.Replace(dir, store, wr.repo, 1)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after %s, the old store's cache is still on disk: %v", name, err)
		}
	}
	ids, err := lockers["read"].RecentlyWritten(ctx)
	if err != nil || !slices.Contains(ids, wr.repo) || slices.Contains(ids, store) {
		t.Errorf("RecentlyWritten names the repo: %v, its store: %v (%v)", slices.Contains(ids, wr.repo), slices.Contains(ids, store), err)
	}
}

// A write that was waiting for the old store's lease when the switch
// happened gets the new store.
func TestAWaitingWriteFollowsASwitch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	store, main := e.clean(t, wr)
	other := NewLocker(e.server(t, "other", serverOpts{}).m)

	w := wr.s.begin(t, wr.repo)
	type acquired struct {
		w   repolock.Write
		err error
	}
	got := make(chan acquired, 1)
	go func() {
		w, err := other.Acquire(context.Background(), repolock.Repo{ID: wr.repo})
		got <- acquired{w, err}
	}()
	time.Sleep(200 * time.Millisecond)
	e.switchTo(t, w, wr.repo, store)
	end(t, w)
	a := <-got
	if a.err != nil {
		t.Fatal(a.err)
	}
	defer endOK(t, a.w)
	if head := cacheRefsOf(t, a.w.Dir())["refs/heads/main"]; head != main {
		t.Fatalf("the waiting write has main at %s, want %s", head, main)
	}
}

// Deleting a repo that moved deletes the store it is on, on a server that
// did not know it had moved, and a repo that is gone stays gone.
func TestRemoveDeletesTheCurrentStore(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main")
	store, _ := e.clean(t, wr)
	w := wr.s.begin(t, wr.repo)
	e.switchTo(t, w, wr.repo, store)
	end(t, w)

	l := NewLocker(e.server(t, "other", serverOpts{}).m)
	repo := repolock.Repo{ID: wr.repo}
	if err := l.Remove(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if st, err := e.refs.State(ctx, store); err != nil || !st.Deleted {
		t.Fatalf("the current store after Remove: %+v, %v", st, err)
	}
	if err := l.Exists(ctx, repo); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("Exists = %v, want ErrRepoGone", err)
	}
	if _, err := l.OpenRead(ctx, repo); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("OpenRead = %v, want ErrRepoGone", err)
	}
	if err := l.Remove(ctx, repo); err != nil {
		t.Fatalf("a second Remove = %v", err)
	}
}

// A server that never touches a repo again after its switch still loses
// the old store's cache, at its next eviction pass and whatever the
// budget; a cache in use, and every live repo's, stays.
func TestDropRetired(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr, kept := e.writer(t), e.writer(t)
	wr.set("refs/heads/main")
	kept.set("refs/heads/main")
	other := e.server(t, "other", serverOpts{})
	sync1(t, other, wr.repo)
	sync1(t, other, kept.repo)
	reading, err := other.m.Open(ctx, wr.repo)
	if err != nil {
		t.Fatal(err)
	}
	store, _ := e.clean(t, wr)
	w := wr.s.begin(t, wr.repo)
	e.switchTo(t, w, wr.repo, store)
	end(t, w)

	if got, err := other.m.DropRetired(ctx); err != nil || len(got) != 0 {
		t.Fatalf("while a read uses the cache: dropped %v, %v", got, err)
	}
	reading.Close()
	other.m.EvictJob().Run(ctx)
	if _, err := os.Stat(dirOf(other, wr.repo)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the replaced store's cache stayed: %v", err)
	}
	if _, err := os.Stat(dirOf(other, kept.repo)); err != nil {
		t.Fatalf("a live repo's cache went: %v", err)
	}
}

// A staged store holds a folder's refs, serves nobody until a switch, and
// then serves them.
func TestStage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main")
	from := e.writer(t)
	main := from.set("refs/heads/main")["refs/heads/main"]
	l := NewLocker(wr.s.m)

	store, err := l.Stage(ctx, dirOf(from.s, from.repo), "main", map[string]bool{strings.Repeat("0", 40): true}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Exists(ctx, repolock.Repo{ID: store}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Fatalf("a staged store answers %v, want gone", err)
	}
	// It is read only as what it is, and its cache then outlives a pass.
	v, err := l.OpenStaged(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if got := cacheRefsOf(t, v.Dir())["refs/heads/main"]; got != main {
		t.Errorf("the staged main is %s, want %s", got, main)
	}
	v.Close()
	if got, err := wr.s.m.DropRetired(ctx); err != nil || len(got) != 0 {
		t.Errorf("dropped %v, %v", got, err)
	}
	if _, err := l.OpenRead(ctx, repolock.Repo{ID: store}); !errors.Is(err, repolock.ErrRepoGone) {
		t.Errorf("a plain read of it: %v, want gone", err)
	}
	w := wr.s.begin(t, wr.repo)
	e.switchTo(t, w, wr.repo, store)
	end(t, w)
	if got := mainAt(t, l, wr.repo); got != main {
		t.Fatalf("main is %s after the switch, want %s", got, main)
	}
}

// A store that has a removed object, or that could not be stored whole, is
// never handed out, and is due for the purge at once.
func TestStageRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		breakIt func(e *env)
		removes bool
		want    error
	}{
		"a removed object": {breakIt: func(*env) {}, removes: true, want: ErrHoldsRemoved},
		"a failed upload":  {breakIt: func(e *env) { e.objs.FailPuts(100) }, want: objstore.ErrInjected},
		"a damaged pack":   {breakIt: func(e *env) { e.objs.CorruptGets(100) }, want: ErrDamagedPack},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			from := e.writer(t)
			main := from.set("refs/heads/main")["refs/heads/main"]
			before := storesUnder(t, e)
			c.breakIt(e)
			removed := map[string]bool{}
			if c.removes {
				removed[main] = true
			}
			store, err := NewLocker(from.s.m).Stage(ctx, dirOf(from.s, from.repo), "main", removed, time.Hour)
			if !errors.Is(err, c.want) || store != "" {
				t.Fatalf("Stage = %q, %v; want %v", store, err, c.want)
			}
			e.objs.FailPuts(0)
			failed := storesUnder(t, e)
			maps.DeleteFunc(failed, func(id string, _ bool) bool { return before[id] })
			if name != "a failed upload" && len(failed) != 1 {
				t.Fatalf("stores with files after the failure: %v, want the failed one", failed)
			}
			for id := range failed {
				due, err := e.refs.PurgeDue(ctx, MinDeleteAge)
				if err != nil || !slices.Contains(due, id) {
					t.Errorf("the failed store %s is not due for the purge (%v)", id, err)
				}
			}
		})
	}
}

// storesUnder is every store with a file in the test's bucket.
func storesUnder(t *testing.T, e *env) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	if err := e.objs.List(context.Background(), "repos/", func(o objstore.Object) error {
		id, _, _ := strings.Cut(strings.TrimPrefix(o.Key, "repos/"), "/")
		out[id] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A replaced store's marker outlives its purge, which it neither blocks
// nor is reported by, and stops a server from serving the store when a
// restored database names it as live again.
func TestMarker(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	old := wr.set("refs/heads/main")["refs/heads/main"]
	repo := repolock.Repo{ID: wr.repo}
	store, main := e.clean(t, wr)
	l := NewLocker(wr.s.m)
	id := ulid.Make().String()

	if err := l.MarkReplaced(ctx, repo, wr.repo, id, nil); err == nil {
		t.Fatal("marked the store the repo is on")
	}
	w := acquire(t, l, wr.repo)
	var saw map[string]string
	if err := l.Switch(ctx, repo, w, store, func(_ context.Context, _ refstore.Tx, refs map[string]string) error {
		saw = refs
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = w.End(ctx)
	if saw["refs/heads/main"] != main {
		t.Errorf("the switch showed main at %s, want the new store's %s", saw["refs/heads/main"], main)
	}
	for range 2 {
		if err := l.MarkReplaced(ctx, repo, wr.repo, id, []byte(`{"a":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	mk, err := ReadMarker(ctx, e.objs, wr.repo, id)
	if err != nil || mk.Repo != wr.repo || mk.To != store || mk.Refs["refs/heads/main"] != main || len(mk.Packs) == 0 || string(mk.Rewrite) != `{"a":1}` {
		t.Fatalf("marker %+v, %v", mk, err)
	}
	if rep, err := Audit(ctx, e.refs, e.objs); err != nil || slices.ContainsFunc(rep.Unrecorded, isMarker) {
		t.Errorf("the audit reports the marker: %v, %v", rep.Unrecorded, err)
	}

	// The database as it was before the switch.
	w = acquire(t, l, wr.repo)
	if err := l.Switch(ctx, repo, w, wr.repo, func(context.Context, refstore.Tx, map[string]string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	_ = w.End(ctx)
	fresh := NewLocker(e.server(t, "restored", serverOpts{}).m)
	if _, err := fresh.OpenRead(ctx, repo); !errors.Is(err, ErrReplaced) {
		t.Fatalf("a server filled a cache from a replaced store: %v", err)
	}
	// To this database nobody is on the new store, and its date has passed.
	if err := l.Release(ctx, store, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := wr.s.m.Purge(ctx, store, PurgeOptions{}); !errors.Is(err, ErrServed) {
		t.Fatalf("a purge of the store with the repo's current history: %v", err)
	}
	if rep, err := Audit(ctx, e.refs, e.objs); err != nil || rep.Replaced[wr.repo] != id {
		t.Errorf("the audit: replaced %v, %v", rep.Replaced, err)
	}
	if by, body, err := fresh.ReplacedBy(ctx, wr.repo); err != nil || by != id || string(body) != `{"a":1}` {
		t.Fatalf("replaced by %s with %s, %v", by, body, err)
	}
	if err := fresh.Recover(ctx, repo, id, time.Hour, func(_ context.Context, _ refstore.Tx, refs map[string]string) error {
		if refs["refs/heads/main"] != main {
			t.Errorf("the recovery showed main at %s, want %s", refs["refs/heads/main"], main)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := mainAt(t, fresh, wr.repo); got != main {
		t.Fatalf("after a recovery main is %s, want %s", got, main)
	}
	// Back to the restored database, and this time a real undo.
	w, err = fresh.Acquire(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.Switch(ctx, repo, w, wr.repo, func(context.Context, refstore.Tx, map[string]string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	_ = w.End(ctx)
	if err := l.MarkRestored(ctx, wr.repo, store, id); err != nil {
		t.Fatal(err)
	}
	if got := mainAt(t, fresh, wr.repo); got != old {
		t.Fatalf("after an undo main is %s, want %s", got, old)
	}
	if rep, err := Audit(ctx, e.refs, e.objs); err != nil || len(rep.Replaced) != 0 {
		t.Errorf("the audit after an undo: replaced %v, %v", rep.Replaced, err)
	}
	if err := l.Release(ctx, store, 0); err != nil {
		t.Fatal(err)
	}
	if res, err := wr.s.m.Purge(ctx, store, PurgeOptions{}); err != nil || len(res.Files) == 0 {
		t.Errorf("the purge of a store an undo left: %+v, %v", res, err)
	}
}

// The purge takes a replaced store's packs and leaves its marker.
func TestPurgeKeepsTheMarker(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	wr := e.writer(t)
	wr.set("refs/heads/main")
	repo := repolock.Repo{ID: wr.repo}
	store, _ := e.clean(t, wr)
	l := NewLocker(wr.s.m)
	w := acquire(t, l, wr.repo)
	if err := l.Switch(ctx, repo, w, store, func(context.Context, refstore.Tx, map[string]string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	_ = w.End(ctx)
	id := ulid.Make().String()
	if err := l.MarkReplaced(ctx, repo, wr.repo, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := l.Release(ctx, wr.repo, 0); err != nil {
		t.Fatal(err)
	}
	res, err := wr.s.m.Purge(ctx, wr.repo, PurgeOptions{usedSlack: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) == 0 || slices.ContainsFunc(res.Files, isMarker) {
		t.Errorf("the purge deleted %v", res.Files)
	}
	if _, err := ReadMarker(ctx, e.objs, wr.repo, id); err != nil {
		t.Errorf("the marker after the purge: %v", err)
	}
	if err := l.Release(ctx, wr.repo, 0); err != nil {
		t.Errorf("release a purged store: %v", err)
	}
}
