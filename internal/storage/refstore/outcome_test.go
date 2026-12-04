package refstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

// Outcome tells a Commit that landed from one that did not, by the pack
// rows, the pending-push row or, with neither, the ref rows; rows that are
// neither all old nor all new are refused as mixed.
func TestOutcome(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a, b, c := oid(), oid(), oid()
	commit(t, s, l, Update{Name: "refs/heads/main", New: a})

	check := func(name string, req CommitRequest, wantCommitted bool, wantVersion int64) {
		t.Helper()
		got, v, err := s.Outcome(ctx, req)
		if err != nil || got != wantCommitted || (wantCommitted && v != wantVersion) {
			t.Errorf("%s: Outcome = %v, %d, %v; want %v, %d", name, got, v, err, wantCommitted, wantVersion)
		}
	}

	// Refs only.
	move := CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", Old: a, New: b}, {Name: "refs/heads/topic", New: c}}}
	check("refs, before", move, false, 0)
	res, err := s.Commit(ctx, move)
	if err != nil {
		t.Fatal(err)
	}
	check("refs, after", move, true, res.Version)
	check("a delete, before", CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/topic", Old: c}}}, false, 0)

	// Packs: the pack row decides, whatever the refs say.
	withPack := CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", Old: b, New: a}},
		Packs: []Pack{{File: "p-" + ulid.Make().String(), Bytes: 1, Objects: 1}}}
	check("pack, before", withPack, false, 0)
	res, err = s.Commit(ctx, withPack)
	if err != nil {
		t.Fatal(err)
	}
	later := commit(t, s, l, Update{Name: "refs/heads/main", Old: a, New: b})
	check("pack, after, refs moved on since", withPack, true, res.Version)
	if later.Version <= res.Version {
		t.Fatal("no later version")
	}

	// A pending-push row.
	push := CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/pushed", New: a}},
		Pending: &PendingPush{ID: ulid.Make().String(), Refs: []Update{{Name: "refs/heads/pushed", New: a}}}}
	check("pending, before", push, false, 0)
	res, err = s.Commit(ctx, push)
	if err != nil {
		t.Fatal(err)
	}
	check("pending, after", push, true, res.Version)

	// Mixed: main is at its new value, topic at neither.
	mixed := CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", Old: a, New: b}, {Name: "refs/heads/topic", Old: a, New: b}}}
	if _, _, err := s.Outcome(ctx, mixed); !errors.Is(err, ErrOutcomeMixed) {
		t.Errorf("mixed rows: %v, want ErrOutcomeMixed", err)
	}
	if _, _, err := s.Outcome(ctx, CommitRequest{Lease: Lease{RepoID: ulid.Make().String()}, Updates: move.Updates}); !errors.Is(err, ErrRepoNotFound) {
		t.Errorf("no repo: %v, want ErrRepoNotFound", err)
	}
}

// Outcome waits for a transaction that still holds the repo's row lock,
// so it never reads before a COMMIT Postgres is still working on.
func TestOutcomeWaitsForTheRowLock(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM repo_state WHERE repo_id = $1 FOR UPDATE`, repo); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := s.Outcome(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", New: oid()}}})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Outcome returned (%v) while a transaction held the row lock", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Every Commit error raised before its COMMIT was sent matches
// ErrNotCommitted, refusals included; the refusals still match their own
// sentinels.
func TestCommitErrorsBeforeCommitAreNotCommitted(t *testing.T) {
	s := store(t)
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	a := oid()
	commit(t, s, l, Update{Name: "refs/heads/main", New: a})

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Commit(cancelled, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/x", New: a}}}); !errors.Is(err, ErrNotCommitted) {
		t.Errorf("a commit that never started: %v, want ErrNotCommitted", err)
	}
	_, err := s.Commit(context.Background(), CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/main", Old: oid(), New: oid()}}})
	var moved *RefMovedError
	if !errors.Is(err, ErrNotCommitted) || !errors.Is(err, ErrRefMoved) || !errors.As(err, &moved) {
		t.Errorf("a moved ref: %v, want ErrNotCommitted and ErrRefMoved", err)
	}
	stale := Lease{RepoID: repo, Holder: "server-b", Epoch: l.Epoch}
	if _, err := s.Commit(context.Background(), CommitRequest{Lease: stale, Updates: []Update{{Name: "refs/heads/y", New: a}}}); !errors.Is(err, ErrNotCommitted) || !errors.Is(err, ErrLeaseLost) {
		t.Errorf("a lost lease: %v, want ErrNotCommitted and ErrLeaseLost", err)
	}
}
