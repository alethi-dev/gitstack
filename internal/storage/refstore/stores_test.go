package refstore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

// staged is a store set aside for a switch, holding main at a commit of
// its own.
func staged(t *testing.T, s *Store) (id, main string) {
	t.Helper()
	id, main = newRepo(t, s), oid()
	l := lease(t, s, id)
	commit(t, s, l, Update{Name: "refs/heads/main", New: main})
	if err := s.ReleaseLease(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	if err := s.StageStore(context.Background(), id, time.Hour); err != nil {
		t.Fatal(err)
	}
	return id, main
}

func versionOf(t *testing.T, s *Store, id string) int64 {
	t.Helper()
	st, err := s.State(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return st.Version
}

func storeOf(t *testing.T, s *Store, repo string) string {
	t.Helper()
	id, err := s.StoreOf(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func isDeleted(t *testing.T, s *Store, id string) bool {
	t.Helper()
	st, err := s.State(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return st.Deleted
}

// A switch makes exactly one store live, carries the version on, and
// switching back restores the row-less start.
func TestSwitchStoreAndBack(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	for range 5 {
		commit(t, s, l, Update{Name: "refs/heads/" + oid(), New: oid()})
	}
	if got := storeOf(t, s, repo); got != repo {
		t.Fatalf("store before = %s", got)
	}
	to, _ := staged(t, s)
	before := versionOf(t, s, repo)
	if err := s.SwitchStore(ctx, Switch{RepoID: repo, Lease: l, Version: before, To: to}, nil); err != nil {
		t.Fatal(err)
	}
	if got := storeOf(t, s, repo); got != to || !isDeleted(t, s, repo) || isDeleted(t, s, to) {
		t.Fatalf("after the switch: store %s, old deleted %v, new deleted %v", got, isDeleted(t, s, repo), isDeleted(t, s, to))
	}
	if v := versionOf(t, s, to); v <= before {
		t.Fatalf("the version went from %d to %d", before, v)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/late", New: oid()}}}); err == nil {
		t.Fatal("a commit on the old store went through after the switch")
	}
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}

	back := lease(t, s, to)
	if err := s.SwitchStore(ctx, Switch{RepoID: repo, Lease: back, Version: versionOf(t, s, to), To: repo}, nil); err != nil {
		t.Fatal(err)
	}
	if got := storeOf(t, s, repo); got != repo || isDeleted(t, s, repo) || !isDeleted(t, s, to) {
		t.Fatalf("after the undo: store %s", got)
	}
	if moved, err := s.MovedStores(ctx); err != nil || moved[repo] != "" {
		t.Fatalf("moved stores = %v, %v", moved, err)
	}
}

// Whatever refuses a switch leaves the repo exactly where it was.
func TestSwitchStoreRefusals(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		change func(t *testing.T, l *Lease, sw *Switch)
		during func(context.Context, Tx) error
		want   error
	}{
		"the caller's own work fails": {during: func(context.Context, Tx) error { return boom }, want: boom},
		"the store moved on": {want: ErrStoreMoved, change: func(t *testing.T, l *Lease, _ *Switch) {
			commit(t, s, *l, Update{Name: "refs/heads/more", New: oid()})
		}},
		"a push is unfinished": {want: ErrStoreBusy, change: func(t *testing.T, l *Lease, sw *Switch) {
			up := []Update{{Name: "refs/heads/pushed", New: oid()}}
			res, err := s.Commit(ctx, CommitRequest{Lease: *l, Updates: up, Pending: &PendingPush{ID: "p1", Refs: up}})
			if err != nil {
				t.Fatal(err)
			}
			sw.Version = res.Version
		}},
		"the lease is lost": {want: ErrLeaseLost, change: func(t *testing.T, l *Lease, _ *Switch) {
			if err := s.ReleaseLease(ctx, *l); err != nil {
				t.Fatal(err)
			}
		}},
		"the target is live": {want: ErrNotStaged, change: func(t *testing.T, _ *Lease, sw *Switch) { sw.To = newRepo(t, s) }},
		"the target is gone": {want: ErrNotStaged, change: func(t *testing.T, _ *Lease, sw *Switch) { sw.To = "nothing" }},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t, s)
			l := lease(t, s, repo)
			commit(t, s, l, Update{Name: "refs/heads/main", New: oid()})
			to, _ := staged(t, s)
			sw := Switch{RepoID: repo, Version: versionOf(t, s, repo), To: to}
			if c.change != nil {
				c.change(t, &l, &sw)
			}
			sw.Lease = l
			if err := s.SwitchStore(ctx, sw, c.during); !errors.Is(err, c.want) {
				t.Fatalf("SwitchStore = %v, want %v", err, c.want)
			}
			if storeOf(t, s, repo) != repo || isDeleted(t, s, repo) || !isDeleted(t, s, to) {
				t.Fatal("the refused switch changed something")
			}
		})
	}
}

// A replaced store is held from the purge until it is released, then goes
// on its own date and not at the general age. The repo stays.
func TestReplacedStoreWaitsForItsRelease(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	to, _ := staged(t, s)
	if err := s.SwitchStore(ctx, Switch{RepoID: repo, Lease: l, Version: versionOf(t, s, repo), To: to}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := s.Purge(ctx, repo, time.Microsecond); !errors.Is(err, ErrNotDue) {
		t.Fatalf("purge of a held store: %v, want ErrNotDue", err)
	}
	if err := s.ReleaseStore(ctx, repo, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.Purge(ctx, repo, time.Microsecond); !errors.Is(err, ErrNotDue) {
		t.Fatalf("purge before the store's date: %v, want ErrNotDue", err)
	}
	if err := s.ReleaseStore(ctx, repo, 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if due, err := s.PurgeDue(ctx, 1000*time.Hour); err != nil || !contains(due, repo) || contains(due, to) {
		t.Fatalf("due = %v, %v", due, err)
	}
	if err := s.Purge(ctx, repo, 1000*time.Hour); err != nil {
		t.Fatal(err)
	}
	if storeOf(t, s, repo) != to || isDeleted(t, s, to) {
		t.Fatal("purging the replaced store touched the live one")
	}
	if err := s.ReleaseStore(ctx, to, 0); !errors.Is(err, ErrNotStaged) {
		t.Fatalf("release of a live store: %v, want ErrNotStaged", err)
	}
}

// A store whose builder died is live until its date, then marked deleted
// for the purge; one set aside, and a plain repo, are left as they are.
func TestRetireStaged(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	died, building, repo := ulid.Make().String(), ulid.Make().String(), ulid.Make().String()
	if err := s.CreateStaged(ctx, died, "main", -time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateStaged(ctx, building, "main", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRepo(ctx, repo, "main"); err != nil {
		t.Fatal(err)
	}
	if st, err := s.State(ctx, died); err != nil || st.Deleted {
		t.Fatalf("a store being built: %+v, %v; want live", st, err)
	}
	if _, err := s.RetireStaged(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{died: true, building: false, repo: false} {
		if st, err := s.State(ctx, id); err != nil || st.Deleted != want {
			t.Errorf("%s: deleted %v, %v; want %v", id, st.Deleted, err, want)
		}
	}
	if due, err := s.PurgeDue(ctx, time.Hour); err != nil || !slices.Contains(due, died) {
		t.Errorf("the dead builder's store is not due: %v", err)
	}
}

// A store that the database lost is made again from a record of it, and a
// live one is never touched.
func TestRestoreStore(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	id, main := ulid.Make().String(), oid()
	pack := Pack{File: oid() + "-" + ulid.Make().String(), Bytes: 10, Objects: 3}
	restore := func(id string) error {
		return s.RestoreStore(ctx, id, "trunk", 7, map[string]string{"refs/heads/trunk": main}, []Pack{pack}, time.Hour)
	}
	for range 2 {
		if err := restore(id); err != nil {
			t.Fatal(err)
		}
		if !isDeleted(t, s, id) || versionOf(t, s, id) != 7 {
			t.Fatalf("restored live, or at version %d", versionOf(t, s, id))
		}
	}
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	if err := s.SwitchStore(ctx, Switch{RepoID: repo, Lease: l, Version: versionOf(t, s, repo), To: id}, nil); err != nil {
		t.Fatal(err)
	}
	sn, err := s.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := sn.LiveRefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := sn.LivePacks(ctx)
	sn.Close(ctx)
	if err != nil || len(refs) != 1 || refs[0].Target != main || len(packs) != 1 || packs[0].File != pack.File || sn.State.DefaultBranch != "trunk" {
		t.Errorf("after the switch: refs %+v, packs %+v, %+v, %v", refs, packs, sn.State, err)
	}
	if err := restore(id); !errors.Is(err, ErrNotStaged) {
		t.Errorf("restored over a live store: %v", err)
	}
}
