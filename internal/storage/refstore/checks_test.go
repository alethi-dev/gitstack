package refstore

import (
	"context"
	"testing"
	"time"
)

func basisOf(t *testing.T, s *Store, repo string) (int64, CheckBasis) {
	t.Helper()
	ctx := context.Background()
	sn, err := s.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer sn.Close(ctx)
	b, err := sn.CheckBasis(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return sn.State.Version, b
}

func record(t *testing.T, s *Store, repo string, full bool, v int64, b CheckBasis) bool {
	t.Helper()
	ok, err := s.RecordCheck(context.Background(), repo, full, v, b)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// The 15-minute check is due until it passes, again after a write, a
// failure or a compaction swap; a full pass covers exactly the swaps its
// snapshot counted.
func TestCheckRecords(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	files := commitPacks(t, s, l, 2)
	due := func() bool {
		t.Helper()
		d, err := s.CheckDue(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if !due() {
		t.Fatal("a repo never checked is not due")
	}
	v, b := basisOf(t, s, repo)
	if !record(t, s, repo, false, v, b) || due() {
		t.Fatal("due right after a pass")
	}
	commitPacks(t, s, l, 1)
	if !due() {
		t.Fatal("not due after a write")
	}
	v, b = basisOf(t, s, repo)
	record(t, s, repo, true, v, b)
	if _, err := s.ReplacePacks(ctx, l, files, Pack{File: "c", Bytes: 1, Objects: 1}); err != nil {
		t.Fatal(err)
	}
	if !due() {
		t.Fatal("not due after a compaction swap, which moves no version")
	}
	time.Sleep(10 * time.Millisecond)
	tomb, err := s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond)
	if err != nil || len(tomb) != 2 || tomb[0].Covered || tomb[1].Covered {
		t.Fatalf("a full pass from before the swap covers it: %+v %v", tomb, err)
	}
	v, b = basisOf(t, s, repo)
	if b.Swaps != 1 {
		t.Fatalf("swap count %d after one swap", b.Swaps)
	}
	record(t, s, repo, true, v, b)
	if due() {
		t.Fatal("due after a full pass that saw the swap")
	}
	tomb, _ = s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond)
	if len(tomb) != 2 || !tomb[0].Covered || !tomb[1].Covered {
		t.Fatalf("a full pass after the swap does not cover it: %+v", tomb)
	}
	if err := s.FailCheck(ctx, repo); err != nil || !due() {
		t.Fatalf("not due after a failure: %v", err)
	}
	// After a failure the replaced packs may be the only good copy.
	if tomb, _ = s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond); tomb[0].Covered {
		t.Fatal("a failed check left the swap covered")
	}
}

// The interleaving the generation exists for: the full check takes
// its snapshot, the 15-minute check fails after it, and the full
// check then passes. Its pass must not be recorded: it would bring the
// swap's coverage back, and the cleanup would delete what may be the only
// good copy. A pass on a snapshot after the failure records.
func TestAnOlderPassNeverUndoesANewerFailure(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	files := commitPacks(t, s, l, 2)
	if _, err := s.ReplacePacks(ctx, l, files, Pack{File: "c", Bytes: 1, Objects: 1}); err != nil {
		t.Fatal(err)
	}
	v, fullBasis := basisOf(t, s, repo)            // 02:00, the full check's snapshot
	if err := s.FailCheck(ctx, repo); err != nil { // 02:15, the 15-minute check fails
		t.Fatal(err)
	}
	if record(t, s, repo, true, v, fullBasis) { // 02:30, the full check passes
		t.Fatal("a pass from before the failure was recorded")
	}
	time.Sleep(10 * time.Millisecond)
	if tomb, _ := s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond); len(tomb) != 2 || tomb[0].Covered {
		t.Fatalf("the late pass covered the swap: %+v", tomb)
	}
	if due, _ := s.CheckDue(ctx, repo); !due {
		t.Fatal("the failure is no longer due")
	}
	v, b := basisOf(t, s, repo)
	if !record(t, s, repo, true, v, b) {
		t.Fatal("a pass after the failure was refused")
	}
	if tomb, _ := s.ReplacedPacksOlderThan(ctx, repo, time.Millisecond); !tomb[0].Covered {
		t.Fatalf("a pass after the failure does not cover the swap: %+v", tomb)
	}
	// A failure on a repo never checked before is recorded too.
	fresh := newRepo(t, s)
	fv, fb := basisOf(t, s, fresh)
	s.FailCheck(ctx, fresh)
	if record(t, s, fresh, false, fv, fb) {
		t.Fatal("a pass from before the first failure was recorded")
	}
}

// A version bump that moves no ref (packs recorded ahead of their refs,
// a default branch change) leaves a passed check standing; the refs
// committing after them make it due, deletes included.
func TestCheckDueFollowsRefsNotTheVersion(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	main, topic := oid(), oid()
	commit(t, s, l, Update{Name: "refs/heads/main", New: main}, Update{Name: "refs/heads/topic", New: topic})
	due := func() bool {
		t.Helper()
		d, err := s.CheckDue(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := s.RepoRecords(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if r.RepoID == repo && r.CheckDue != d {
				t.Fatalf("CheckDue %v, RepoRecords %v", d, r.CheckDue)
			}
		}
		return d
	}
	v, b := basisOf(t, s, repo)
	if !record(t, s, repo, false, v, b) || due() {
		t.Fatal("due right after a pass")
	}
	for i := range 3 {
		f := "ahead-" + oid()[:8]
		if err := s.BeginUpload(ctx, repo, f); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddPacks(ctx, l, []Pack{{File: f, Bytes: 1, Objects: 1}}); err != nil {
			t.Fatal(err)
		}
		if due() {
			t.Fatalf("due after %d packs recorded ahead of their refs", i+1)
		}
	}
	if _, err := s.SetDefaultBranch(ctx, l, "topic"); err != nil {
		t.Fatal(err)
	}
	if due() {
		t.Fatal("due after a default branch change")
	}
	commit(t, s, l, Update{Name: "refs/heads/main", Old: main, New: oid()})
	if !due() {
		t.Fatal("not due after the refs committed")
	}
	v, b = basisOf(t, s, repo)
	record(t, s, repo, false, v, b)
	commit(t, s, l, Update{Name: "refs/heads/topic", Old: topic})
	if !due() {
		t.Fatal("not due after a delete")
	}
}
