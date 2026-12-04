package local

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// Repair's read of the repo's reviews stamps the repo's current name into
// a record that carries another one (a rename interrupted between its two
// databases' writes) instead of skipping it.
func TestRestoreReviewsRestampsRenamedRecords(t *testing.T) {
	_, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	h := storetest.MustOpen(t, fx.Bare)
	rec, version, err := h.LoadReview(ctx, "R1")
	if err != nil {
		t.Fatal(err)
	}
	current := rec.Repo
	rec.Repo = "dev/name-before-rename"
	if _, err := store.SaveReview(ctx, h, rec, version); err != nil {
		t.Fatal(err)
	}
	got, err := restoreReviews(ctx, h, current)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range got {
		found = found || r.ReviewID == "R1"
	}
	if !found {
		t.Fatalf("restoreReviews skipped R1: %d reviews", len(got))
	}
	after, _, err := h.LoadReview(ctx, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if after.Repo != current {
		t.Fatalf("R1's repo = %q, want %q", after.Repo, current)
	}
}
