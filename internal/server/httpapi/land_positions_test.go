package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestManualLandHealsPositionGaps pins the partial-land heal: an open stack
// whose positions were left at 6, 7 (an abandon after a partial land once
// numbered survivors by manifest row) must land instead of refusing with
// dependency_not_landed, and the survivor is renumbered from 1.
func TestManualLandHealsPositionGaps(t *testing.T) {
	t.Parallel()
	ts, srv, _, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	c1 := commitFile(t, bare, base, "a.txt", "a\n")
	c2 := commitFile(t, bare, c1, "b.txt", "b\n")
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R6", "feat", 6, base, c1),
		openReviewWithPatchsetTree(t, bare, "R7", "feat", 7, c1, c2),
	} {
		if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	coverBranch(t, bare, "R7")

	res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R6/land", `{}`, "test-token")
	if res.StatusCode != 200 {
		t.Fatalf("status %d (code %q), want 200", res.StatusCode, errCode(t, res))
	}
	if got := reviewStatus(t, bare, "R6"); got != store.StatusLanded {
		t.Errorf("R6 status = %q; want landed", got)
	}
	r7, _, err := storetest.LoadReview(context.Background(), bare, "R7")
	if err != nil {
		t.Fatal(err)
	}
	if r7.PositionInStack != 1 {
		t.Errorf("R7 position = %d; want 1 after landing R6", r7.PositionInStack)
	}
}
