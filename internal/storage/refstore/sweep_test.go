package refstore

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/tally"
)

// The claim returns only files no row names, is idempotent, and from then
// on Commit and ReplacePacks refuse the claimed files.
func TestClaimOrphans(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	files := commitPacks(t, s, l, 2)
	for _, f := range []string{"orphan-a", "orphan-b"} {
		if err := s.BeginUpload(ctx, repo, f); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ClaimOrphans(ctx, repo, []string{files[0], "orphan-b", "orphan-a", "stranger"})
	if err != nil || !slices.Equal(got.Claimed, []string{"orphan-a", "orphan-b"}) || !slices.Equal(got.Unknown, []string{"stranger"}) {
		t.Fatalf("claim: %+v %v", got, err)
	}
	// A run that died before deleting finds its claims again.
	if got, err := s.ClaimOrphans(ctx, repo, []string{"orphan-a"}); err != nil || !slices.Equal(got.Claimed, []string{"orphan-a"}) {
		t.Fatalf("second claim: %+v %v", got, err)
	}
	if err := s.EndUploads(ctx, repo, []string{"orphan-a"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ClaimOrphans(ctx, repo, []string{"orphan-a"}); len(got.Claimed) != 0 || len(got.Unknown) != 1 {
		t.Fatalf("claim after its upload record went: %+v", got)
	}
	v := version(t, s, repo)
	_, err = s.Commit(ctx, CommitRequest{Lease: l,
		Updates: []Update{{Name: "refs/heads/late", New: oid()}},
		Packs:   []Pack{{File: "orphan-a", Bytes: 1, Objects: 1}}})
	if !errors.Is(err, ErrPackSwept) {
		t.Fatalf("commit of a swept pack: %v, want ErrPackSwept", err)
	}
	if version(t, s, repo) != v {
		t.Fatal("a refused commit moved the version")
	}
	if _, err := s.ReplacePacks(ctx, l, files, Pack{File: "orphan-b", Bytes: 1, Objects: 1}); !errors.Is(err, ErrPackSwept) {
		t.Fatalf("swap to a swept pack: %v, want ErrPackSwept", err)
	}
	if _, err := s.ClaimOrphans(ctx, ulid.Make().String(), []string{"x"}); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("claim on a repo with no row: %v", err)
	}
}

// The race the sweep exists for: a commit recording a pack and a sweep
// claiming it, at once. Exactly one wins, every time: either the row
// exists and the claim leaves the file alone, or the claim exists and the
// commit is refused.
func TestClaimAndCommitNeverBothWin(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	for i := range 40 {
		file := "race-" + ulid.Make().String()
		if err := s.BeginUpload(ctx, repo, file); err != nil {
			t.Fatal(err)
		}
		var (
			wg       sync.WaitGroup
			claimed  Orphans
			claimErr error
			commitE  error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			claimed, claimErr = s.ClaimOrphans(ctx, repo, []string{file})
		}()
		go func() {
			defer wg.Done()
			_, commitE = s.Commit(ctx, CommitRequest{Lease: l,
				Updates: []Update{{Name: "refs/heads/" + file, New: oid()}},
				Packs:   []Pack{{File: file, Bytes: 1, Objects: 1}}})
		}()
		wg.Wait()
		if claimErr != nil {
			t.Fatal(claimErr)
		}
		committed := commitE == nil
		if commitE != nil && !errors.Is(commitE, ErrPackSwept) {
			t.Fatal(commitE)
		}
		if committed == (len(claimed.Claimed) == 1) {
			t.Fatalf("round %d: committed %v and claimed %v", i, committed, claimed)
		}
	}
}

// An upload's record goes when its commit records the pack, in the same
// transaction; a repo with no row refuses the record, so nothing is
// uploaded for it.
func TestUploadRecords(t *testing.T) {
	t.Parallel()
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	if err := s.BeginUpload(ctx, repo, "f"); err != nil {
		t.Fatal(err)
	}
	uploads := func() []string {
		sn, err := s.Snapshot(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		defer sn.Close(ctx)
		u, err := sn.UploadsOf(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if got := uploads(); !slices.Equal(got, []string{"f"}) {
		t.Fatalf("records %v", got)
	}
	if _, err := s.Commit(ctx, CommitRequest{Lease: l, Updates: []Update{{Name: "refs/heads/m", New: oid()}},
		Packs: []Pack{{File: "f", Bytes: 1, Objects: 1}}}); err != nil {
		t.Fatal(err)
	}
	if got := uploads(); len(got) != 0 {
		t.Fatalf("records after the commit %v", got)
	}
	if err := s.BeginUpload(ctx, ulid.Make().String(), "g"); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("record for a repo with no row: %v", err)
	}
}

// Recording an upload is one round trip to Postgres: the commit step
// makes it before every pack it uploads. The budget may only go down.
func TestBeginUploadRoundTrips(t *testing.T) {
	t.Parallel()
	s := store(t)
	repo := newRepo(t, s)
	ctx, totals := tally.With(context.Background())
	if err := s.BeginUpload(ctx, repo, "pack-a"); err != nil {
		t.Fatal(err)
	}
	if n := totals.Count(tally.Postgres); n != 1 {
		t.Fatalf("BeginUpload made %d round trips to Postgres, want 1", n)
	}
}
