package autorevert

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func newTestStore(t *testing.T) (*Store, *db.Queries) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertRepo(context.Background(), db.InsertRepoParams{
		ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-10-17T00:00:00Z", Visibility: "private", DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	return NewStoreRW(sqlDB, sqlDB), q
}

func TestStoreCreateIsOncePerLandTop(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	red := Red{Namespace: "acme", Name: "site", TopSHA: "aaaa", State: StateRetrying,
		Data: Data{BaseBranch: "main", Failing: []CheckRun{{Name: "build", Result: Fail, GitHubID: 7}}}}
	if created, err := s.Create(ctx, red, now); err != nil || !created {
		t.Fatalf("first Create = %v, %v; want created", created, err)
	}
	red.State = StateSearching
	if created, err := s.Create(ctx, red, now); err != nil || created {
		t.Fatalf("second Create = %v, %v; want the first trigger's row kept", created, err)
	}
	got, found, err := s.Get(ctx, "acme", "site", "aaaa")
	if err != nil || !found || got.State != StateRetrying || got.Version != 1 || got.Data.Failing[0].GitHubID != 7 || !got.CreatedAt.Equal(now) {
		t.Fatalf("Get = %+v, %v, %v", got, found, err)
	}
	if _, found, _ := s.Get(ctx, "acme", "site", "bbbb"); found {
		t.Fatal("Get of an unknown top found a row")
	}
}

func TestStoreUpdateComparesVersion(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	if _, err := s.Create(ctx, Red{Namespace: "acme", Name: "site", TopSHA: "aaaa", State: StateRetrying}, now); err != nil {
		t.Fatal(err)
	}
	a, _, _ := s.Get(ctx, "acme", "site", "aaaa")
	b := a
	a.State, a.RevertBranch = StateReverting, "autorevert-r1"
	a, err := s.Update(ctx, a, now.Add(time.Minute))
	if err != nil || a.Version != 2 {
		t.Fatalf("Update = %+v, %v", a, err)
	}
	b.State = StatePassed
	if _, err := s.Update(ctx, b, now.Add(2*time.Minute)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale Update = %v; want ErrConflict, so the loser never acts", err)
	}
	open, err := s.ListOpen(ctx)
	if err != nil || len(open) != 1 || open[0].State != StateReverting {
		t.Fatalf("ListOpen = %+v, %v", open, err)
	}
	got, found, err := s.ByRevertBranch(ctx, "acme", "site", "autorevert-r1")
	if err != nil || !found || got.TopSHA != "aaaa" {
		t.Fatalf("ByRevertBranch = %+v, %v, %v", got, found, err)
	}
	if _, found, _ := s.ByRevertBranch(ctx, "acme", "site", ""); found {
		t.Fatal("ByRevertBranch(\"\") found a row")
	}
	a.State = StateReverted
	if _, err := s.Update(ctx, a, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if open, _ := s.ListOpenForRepo(ctx, "acme", "site"); len(open) != 0 {
		t.Fatalf("a finished red is still open: %+v", open)
	}
}

func TestStoreRevertedReviews(t *testing.T) {
	ctx := context.Background()
	s, q := newTestStore(t)
	at := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	if _, found, err := s.RevertedReview(ctx, "acme", "site", "R1"); err != nil || found {
		t.Fatalf("RevertedReview before = %v, %v", found, err)
	}
	in := Reverted{ReviewID: "R1", RevertReviewID: "R9", BaseBranch: "main", RedSHA: "cccc",
		Checks: []CheckRun{{Name: "build", Result: Fail, URL: "https://ci/1"}}, At: at}
	if err := s.MarkReverted(ctx, "acme", "site", in); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.RevertedReview(ctx, "acme", "site", "R1")
	if err != nil || !found || got.RevertReviewID != "R9" || got.Checks[0].URL != "https://ci/1" || !got.At.Equal(at) {
		t.Fatalf("RevertedReview = %+v, %v, %v", got, found, err)
	}
	// A nil store (no database wired) reverts nothing.
	var none *Store
	if _, found, err := none.RevertedReview(ctx, "acme", "site", "R1"); found || err != nil {
		t.Fatalf("nil store = %v, %v", found, err)
	}
	// Deleting the repo drops its rows.
	if _, err := q.DeleteRepo(ctx, db.DeleteRepoParams{Namespace: "acme", Name: "site"}); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.RevertedReview(ctx, "acme", "site", "R1"); found {
		t.Fatal("reverted_reviews row outlived its repo")
	}
}

func TestStoreClaimsAndRevertedBy(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t)
	if ok, err := s.Claimed(ctx, "acme", "site", "c2"); err != nil || ok {
		t.Fatalf("Claimed before = %v, %v", ok, err)
	}
	for range 2 {
		if err := s.Claim(ctx, "acme", "site", "c2", "c3"); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.Claimed(ctx, "acme", "site", "c2"); err != nil || !ok {
		t.Fatalf("Claimed after = %v, %v", ok, err)
	}
	at := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	for _, r := range []Reverted{{ReviewID: "R1", RevertReviewID: "R9", At: at}, {ReviewID: "R2", RevertReviewID: "R8", At: at}, {ReviewID: "R4", RevertReviewID: "R7", At: at}} {
		if err := s.MarkReverted(ctx, "acme", "site", r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RevertedBy(ctx, "acme", "site", []string{"R8", "R9"})
	if err != nil || strings.Join(got, ",") != "R1,R2" {
		t.Fatalf("RevertedBy = %v, %v", got, err)
	}
	// The gate's lookup sees a revert branch only while its red reverts.
	now := time.Now()
	if _, err := s.Create(ctx, Red{Namespace: "acme", Name: "site", TopSHA: "c5", State: StateNotified, RevertBranch: "autorevert-r5-x"}, now); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.ByRevertBranch(ctx, "acme", "site", "autorevert-r5-x"); found {
		t.Fatal("a finished red's branch reads as reverting")
	}
}
