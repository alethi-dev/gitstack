package policyevals_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/policyevals"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func seed(t *testing.T) (*policyevals.Store, *time.Time, string) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	repoID := repotest.ID("acme", "site")
	if err := db.New(sqlDB).InsertRepo(context.Background(), db.InsertRepoParams{ID: repoID, Namespace: "acme", Name: "site",
		OwnerULID: "01OWNER", CreatedAt: "2026-12-05T00:00:00Z", Visibility: "private", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	return policyevals.NewStore(sqlDB, sqlDB).WithClock(func() time.Time { return now }), &now, repoID
}

func claim(t *testing.T, s *policyevals.Store) []policyevals.Eval {
	t.Helper()
	got, err := s.Claim(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A burst of events on a stack is one evaluation, and a claimed one is
// not claimed again while its lease holds.
func TestBurstIsOneEvaluation(t *testing.T) {
	ctx := context.Background()
	s, _, repoID := seed(t)
	woke := 0
	s.OnEnqueue(func() { woke++ })
	for range 3 {
		if err := s.Enqueue(ctx, repoID, "dana/tagline"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Enqueue(ctx, repoID, "dana/other"); err != nil {
		t.Fatal(err)
	}
	got := claim(t, s)
	if len(got) != 2 || woke != 4 {
		t.Fatalf("claimed %d, woke %d; want 2 and 4", len(got), woke)
	}
	if again := claim(t, s); len(again) != 0 {
		t.Fatalf("claimed %d under the lease; want 0", len(again))
	}
	for _, e := range got {
		if err := s.Finish(ctx, e, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if again := claim(t, s); len(again) != 0 {
		t.Fatalf("claimed %d after finishing; want 0", len(again))
	}
}

// An event during a pass is evaluated again after it, and a pass that
// asks to run again later is due only then.
func TestEventDuringPassAndLaterRun(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	if err := s.Enqueue(ctx, repoID, "dana/tagline"); err != nil {
		t.Fatal(err)
	}
	got := claim(t, s)
	if err := s.Enqueue(ctx, repoID, "dana/tagline"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, got[0], now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got = claim(t, s)
	if len(got) != 1 {
		t.Fatalf("claimed %d after an event during the pass; want 1", len(got))
	}
	if err := s.Finish(ctx, got[0], now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if again := claim(t, s); len(again) != 0 {
		t.Fatalf("claimed %d before the later run; want 0", len(again))
	}
	*now = now.Add(5 * time.Minute)
	if again := claim(t, s); len(again) != 1 {
		t.Fatalf("claimed %d at the later run; want 1", len(again))
	}
}
