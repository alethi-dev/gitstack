package refstore

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/oklog/ulid/v2"
)

func repoRecord(t *testing.T, s *Store, repo string) (RepoRecord, bool) {
	t.Helper()
	all, err := s.RepoRecords(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if r.RepoID == repo {
			return r, true
		}
	}
	return RepoRecord{}, false
}

// A repo's record: its state and its check failures, joined with its
// checks; only a pass of the same speed or a stronger one clears a check
// failure.
func TestRepoRecords(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	l := lease(t, s, repo)
	commit(t, s, l, Update{Name: "refs/heads/main", New: oid()}, Update{Name: "refs/heads/b", New: oid()})

	r, ok := repoRecord(t, s, repo)
	if !ok || !r.Stored || r.Version != 1 || r.Refs != 2 || !r.CheckFailedAt.IsZero() || !r.CheckDue {
		t.Fatalf("before any check: %+v (found %v)", r, ok)
	}

	// A failed full check stands through a connectivity pass, and falls to
	// a full one.
	if err := s.RecordCheckFailure(ctx, repo, "full", "fsck: bad object"); err != nil {
		t.Fatal(err)
	}
	r, _ = repoRecord(t, s, repo)
	if !r.CheckFailing() || r.CheckKind != "full" || r.CheckError != "fsck: bad object" {
		t.Fatalf("after a failed check: %+v", r)
	}
	if err := s.FailCheck(ctx, repo); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	basis := CheckBasis{Generation: 1}
	if ok, err := s.RecordCheck(ctx, repo, false, 1, basis); err != nil || !ok {
		t.Fatalf("record connectivity pass: %v %v", ok, err)
	}
	if r, _ = repoRecord(t, s, repo); !r.CheckFailing() {
		t.Fatalf("a connectivity pass cleared a failed full check: %+v", r)
	}
	if ok, err := s.RecordCheck(ctx, repo, true, 1, basis); err != nil || !ok {
		t.Fatalf("record full pass: %v %v", ok, err)
	}
	if r, _ = repoRecord(t, s, repo); r.CheckFailing() || r.CheckDue {
		t.Fatalf("after a full pass: %+v", r)
	}

	// A check record for a repo with no row is listed too.
	orphan := ulid.Make().String()
	if err := s.RecordCheckFailure(ctx, orphan, "connectivity", "missing object"); err != nil {
		t.Fatal(err)
	}
	if r, ok := repoRecord(t, s, orphan); !ok || r.Stored || r.CheckError != "missing object" {
		t.Fatalf("record without a row: %+v (found %v)", r, ok)
	}
}

// The purge removes the repo's check record with its other rows.
func TestPurgeDropsTheCheckRecord(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	repo := newRepo(t, s)
	if err := s.RecordCheckFailure(ctx, repo, "full", "fsck: bad object"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if r, _ := repoRecord(t, s, repo); !r.Deleted || r.DeletedAt.IsZero() {
		t.Fatalf("deleted repo: %+v", r)
	}
	if err := s.Purge(ctx, repo, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok := repoRecord(t, s, repo); ok {
		t.Fatal("the purge left the check record")
	}
}

// Connect reaches the database without migrating it.
func TestConnect(t *testing.T) {
	store(t)
	c, err := Connect(context.Background(), pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.RepoRecords(context.Background()); err != nil {
		t.Fatal(err)
	}
}
