package refstore

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// HealthCounts: a repo counts as mismatched while a failed check stands
// (by CheckFailing's rule) or while it has an open anomaly, once per repo
// and never once deleted. Its own database, since the counts are
// database-wide.
func TestHealthCounts(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	counts := func() HealthCounts {
		t.Helper()
		c, err := s.HealthCounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// failing is the Go rule's count, which the SQL must equal.
	failing := func() int {
		t.Helper()
		all, err := s.RepoRecords(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range all {
			if r.CheckFailing() && !r.Deleted {
				n++
			}
		}
		return n
	}
	if c := counts(); c != (HealthCounts{}) {
		t.Fatalf("fresh: %+v", c)
	}

	a, b := newRepo(t, s), newRepo(t, s)
	l := lease(t, s, a)
	commitPacks(t, s, l, 1)
	if c := counts(); c.Mismatched != 0 || c.CheckOldest <= 0 || c.CheckOldest > time.Minute {
		t.Fatalf("a repo never checked (counts from its first pack): %+v", c)
	}

	// A failed full check stands through a connectivity pass and falls to
	// a full one.
	if err := s.RecordCheckFailure(ctx, a, "full", "fsck: bad object"); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c.Mismatched != 1 || failing() != 1 {
		t.Fatalf("a failed full check: %+v (Go rule %d)", c, failing())
	}
	if err := s.FailCheck(ctx, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	basis := CheckBasis{Generation: 1}
	if ok, err := s.RecordCheck(ctx, a, false, 1, basis); err != nil || !ok {
		t.Fatalf("connectivity pass: %v %v", ok, err)
	}
	if c := counts(); c.Mismatched != 1 || failing() != 1 {
		t.Fatalf("after a connectivity pass: %+v (Go rule %d)", c, failing())
	}
	if ok, err := s.RecordCheck(ctx, a, true, 1, basis); err != nil || !ok {
		t.Fatalf("full pass: %v %v", ok, err)
	}
	if c := counts(); c.Mismatched != 0 || failing() != 0 {
		t.Fatalf("after a full pass: %+v (Go rule %d)", c, failing())
	}
	if _, err := s.pool.Exec(ctx, `UPDATE repo_checks SET passed_at = now() - interval '50 hours' WHERE repo_id = $1`, a); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c.CheckOldest < 50*time.Hour || c.CheckOldest > 51*time.Hour {
		t.Fatalf("a repo last checked 50 hours ago: %+v", c)
	}

	// A failed connectivity check with no pass ever, and an open anomaly
	// on another repo: two repos.
	if err := s.RecordCheckFailure(ctx, a, "connectivity", "missing object"); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c.Mismatched != 1 {
		t.Fatalf("a failed check: %+v", c)
	}
	if err := s.RecordAnomaly(ctx, Anomaly{RepoID: b, Name: "refs/heads/x", Kind: AnomalyDeleteNotApplied, Detail: "test"}); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c.Mismatched != 2 {
		t.Fatalf("two repos wrong: %+v", c)
	}
	// Deleted, b's open anomaly still counts (a purge waits on it).
	if err := s.MarkDeleted(ctx, b); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c.Mismatched != 2 {
		t.Fatalf("deleted with an open anomaly: %+v", c)
	}
	open, err := s.Anomalies(ctx, b)
	if err != nil || len(open) != 1 {
		t.Fatalf("anomalies: %+v %v", open, err)
	}
	if err := s.ResolveAnomaly(ctx, b, open[0].ID); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c.Mismatched != 1 {
		t.Fatalf("deleted, anomaly resolved: %+v", c)
	}
}
