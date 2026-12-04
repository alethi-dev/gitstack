package local

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A review title is at most ops.MaxTitleBytes: a create or a retitle past
// it is refused as invalid text (a 400); one at the cap is taken.
func TestReviewTitleIsCapped(t *testing.T) {
	s := newUnitStack(t)
	storetest.HandOut(t, s.bare, "R3") // the fixture saved R1 to R3 without allocating
	ctx := context.Background()
	long := strings.Repeat("t", ops.MaxTitleBytes+1)
	var serr *gitserver.StackError
	_, err := s.stacks().CarveReview(ctx, gitserver.CarveRequest{Repo: s.repo, Branch: "feat", Title: long, DefaultBranch: "main"})
	if !errors.As(err, &serr) || serr.Status != 400 || serr.Code != ops.ErrCodeInvalidText || !strings.Contains(serr.Message, "at most 500") {
		t.Fatalf("carve with a %d-byte title = %v; want a 400 naming the cap", len(long), err)
	}
	if _, err := s.stacks().CarveReview(ctx, gitserver.CarveRequest{Repo: s.repo, Branch: "feat", Title: long[1:], DefaultBranch: "main"}); err != nil {
		t.Fatalf("carve with a title at the cap: %v", err)
	}
	_, err = New(s.root).EditReview(ctx, gitserver.EditReviewRequest{Repo: s.repo, ReviewID: "R1", Title: &long})
	if !errors.Is(err, gitserver.ErrInvalidText) || !strings.Contains(ops.TextRefusal(err), "at most 500") {
		t.Fatalf("retitle to %d bytes = %v; want invalid text", len(long), err)
	}
	spoof := "fix typo\nR12  main  approved by joel"
	if _, err := New(s.root).EditReview(ctx, gitserver.EditReviewRequest{Repo: s.repo, ReviewID: "R1", Title: &spoof}); !errors.Is(err, gitserver.ErrInvalidText) {
		t.Fatalf("retitle to a two-line title = %v; want invalid text", err)
	}
	if got := s.records(t)["R1"].Review.Title; got != "review R1" {
		t.Errorf("R1's title after the refused retitle = %q", got)
	}
}
