package refstore

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// Purge takes every row of a repo deleted long enough ago, and nothing of
// any other repo.
func TestPurge(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo, other := newRepo(t, s), newRepo(t, s)
	for _, r := range []string{repo, other} {
		l := lease(t, s, r)
		commitPacks(t, s, l, 2)
		if _, err := s.ClaimOrphans(ctx, r, []string{"orphan"}); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordAnomaly(ctx, Anomaly{RepoID: r, Name: "refs/heads/x", Kind: AnomalyDeleteNotApplied, Detail: "test"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/pushed", New: oid()}},
			Pending: &PendingPush{ID: "p1", Refs: []Update{{Name: "refs/heads/pushed"}}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseLease(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Purge(ctx, repo, 0); !errors.Is(err, ErrNotDue) {
		t.Fatalf("purge of a live repo: %v, want ErrNotDue", err)
	}
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := s.Purge(ctx, repo, time.Hour); !errors.Is(err, ErrNotDue) {
		t.Fatalf("purge of a repo deleted just now: %v, want ErrNotDue", err)
	}
	time.Sleep(10 * time.Millisecond)
	due, err := s.PurgeDue(ctx, time.Millisecond)
	if err != nil || !contains(due, repo) || contains(due, other) {
		t.Fatalf("due %v %v", due, err)
	}
	if err := s.Purge(ctx, repo, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := s.State(ctx, repo); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("state after purge: %v", err)
	}
	if err := s.Purge(ctx, repo, time.Millisecond); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("second purge: %v", err)
	}
	if err := s.Restore(ctx, repo); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("restore after purge: %v", err)
	}
	if purged, err := s.IsPurged(ctx, repo); err != nil || !purged {
		t.Fatalf("purged %v %v", purged, err)
	}
	if purged, err := s.IsPurged(ctx, other); err != nil || purged {
		t.Fatalf("the other repo purged %v %v", purged, err)
	}
	if err := s.CreateRepo(ctx, repo, "main"); !errors.Is(err, ErrRepoPurged) {
		t.Fatalf("create of a purged id: %v, want ErrRepoPurged", err)
	}
	if got := rows(t, s, other); len(got) != 3 {
		t.Fatalf("the other repo's rows %v", got)
	}
	if a, err := s.Anomalies(ctx, other); err != nil || len(a) != 1 {
		t.Fatalf("the other repo's anomalies %v %v", a, err)
	}
	if p, err := s.PendingPushes(ctx, other, -time.Hour); err != nil || len(p) != 1 {
		t.Fatalf("the other repo's pending pushes %v %v", p, err)
	}
}

// A live lease holds a purge off: a write may be in flight. An expired
// one does not, and its holder can commit nothing after the purge.
func TestPurgeWaitsForALiveLease(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l, err := s.AcquireLease(ctx, repo, "server-a", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := s.Purge(ctx, repo, time.Millisecond); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("purge under a live lease: %v, want ErrLeaseHeld", err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := s.Purge(ctx, repo, time.Millisecond); err != nil {
		t.Fatalf("purge after the lease expired: %v", err)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/late", New: oid()}}}); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("commit by the old holder after the purge: %v", err)
	}
	if err := s.RenewLease(ctx, l, time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renewal after the purge: %v", err)
	}
}

// Restore and purge at once: exactly one wins.
func TestRestoreAndPurgeNeverBothWin(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	for range 20 {
		repo := newRepo(t, s)
		if err := s.MarkDeleted(ctx, repo); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var restoreErr, purgeErr error
		wg.Add(2)
		go func() { defer wg.Done(); restoreErr = s.Restore(ctx, repo) }()
		go func() { defer wg.Done(); purgeErr = s.Purge(ctx, repo, -time.Hour) }()
		wg.Wait()
		_, stateErr := s.State(ctx, repo)
		switch {
		case restoreErr == nil && errors.Is(purgeErr, ErrNotDue) && stateErr == nil:
		case purgeErr == nil && errors.Is(restoreErr, ErrRepoNotFound) && errors.Is(stateErr, ErrRepoNotFound):
		default:
			t.Fatalf("restore %v, purge %v, state %v", restoreErr, purgeErr, stateErr)
		}
	}
}

// Creating a repo under an id while that id is being purged never leaves
// the repo existing: the create waits for the purge and then sees its
// record.
func TestCreateRacingPurgeOfTheSameID(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	for range 20 {
		repo := newRepo(t, s)
		if err := s.MarkDeleted(ctx, repo); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var createErr, purgeErr error
		wg.Add(2)
		go func() { defer wg.Done(); purgeErr = s.Purge(ctx, repo, -time.Hour) }()
		go func() { defer wg.Done(); createErr = s.CreateRepo(ctx, repo, "main") }()
		wg.Wait()
		if purgeErr != nil {
			t.Fatal(purgeErr)
		}
		if !errors.Is(createErr, ErrRepoPurged) && !errors.Is(createErr, ErrRepoExists) {
			t.Fatalf("create beside a purge: %v", createErr)
		}
		if _, err := s.State(ctx, repo); !errors.Is(err, ErrRepoNotFound) {
			t.Fatalf("the purged id exists again: %v", err)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestRepos(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	a, b := newRepo(t, s), newRepo(t, s)
	commit(t, s, lease(t, s, a), Update{Name: "refs/heads/main", New: oid()})
	if err := s.MarkDeleted(ctx, b); err != nil {
		t.Fatal(err)
	}
	all, err := s.Repos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]RepoInfo{}
	for _, r := range all {
		got[r.ID] = r
	}
	if got[a] != (RepoInfo{ID: a, Version: 1}) || got[b] != (RepoInfo{ID: b, Deleted: true}) {
		t.Fatalf("repos %v, %v", got[a], got[b])
	}
}

// RecentlyWritten orders the live repos by their newest pack's ULID,
// newest first, and leaves out deleted repos and repos with no pack.
func TestRecentlyWritten(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	add := func(repo, ulid string) {
		t.Helper()
		f := oid()[:8] + "-" + ulid
		if err := s.BeginUpload(ctx, repo, f); err != nil {
			t.Fatal(err)
		}
		l := lease(t, s, repo)
		if _, err := s.AddPacks(ctx, l, []Pack{{File: f, Bytes: 1, Objects: 1}}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseLease(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	older, newer, gone, empty := newRepo(t, s), newRepo(t, s), newRepo(t, s), newRepo(t, s)
	add(older, "01M00000000000000000000003")
	add(newer, "01M00000000000000000000001")
	add(newer, "01M00000000000000000000009") // its newest pack is the newest
	add(older, "01M00000000000000000000005")
	add(gone, "01M0000000000000000000000Z")
	if err := s.MarkDeleted(ctx, gone); err != nil {
		t.Fatal(err)
	}
	all, err := s.RecentlyWritten(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mine := map[string]bool{older: true, newer: true, gone: true, empty: true}
	var got []string
	for _, id := range all {
		if mine[id] {
			got = append(got, id)
		}
	}
	if want := []string{newer, older}; !slices.Equal(got, want) {
		t.Fatalf("recently written %v, want %v", got, want)
	}
}
