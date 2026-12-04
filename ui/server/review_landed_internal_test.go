package server

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func TestHistoryLandedURL(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 26, 23, 30, 0, 0, time.FixedZone("x", -7*3600))
	cases := []struct {
		base, want string
		at         time.Time
	}{
		// 23:30 at UTC-7 is 06:30 UTC the next day: the day filter is UTC's.
		{"main", "/dev/sandbox/history?day=2026-09-27T00%3A00%3A00Z#R5", at},
		{"", "/dev/sandbox/history?day=2026-09-27T00%3A00%3A00Z#R5", at},
		{"release", "/dev/sandbox/history?branch=release&day=2026-09-27T00%3A00%3A00Z#R5", at},
		{"main", "/dev/sandbox/history#R5", time.Time{}},
	}
	for _, c := range cases {
		if got := historyLandedURL("dev", "sandbox", c.base, "main", c.at, "R5"); got != c.want {
			t.Errorf("historyLandedURL(%q) = %q, want %q", c.base, got, c.want)
		}
	}
}

func TestLandedTogether(t *testing.T) {
	t.Parallel()
	es := []landedEntry{
		landed("R3", "a", 3, "2026-09-26T10:01:00Z", "L2"),
		landed("R2", "a", 2, "2026-09-26T10:00:00Z", "L1"),
		landed("R1", "a", 1, "2026-09-26T10:00:00Z", "L1"),
	}
	sortLanded(es)
	groupLanded(es)
	got := landedTogether("dev", "sandbox", es, "R1")
	if len(got) != 1 || got[0].ReviewID != "R2" || got[0].URL != "/dev/sandbox/reviews/R2" {
		t.Errorf("together(R1) = %+v, want [R2]", got)
	}
	if got := landedTogether("dev", "sandbox", es, "R3"); len(got) != 0 {
		t.Errorf("together(R3) = %+v, want none", got)
	}
	if got := landedTogether("dev", "sandbox", es, "R9"); got != nil {
		t.Errorf("together(R9) = %+v, want nil", got)
	}
}

// TestLandedStack pins store.LandedStack, the landed review page's stack:
// the reviews of one land, plus earlier batches chained through
// UppersAtLand, base first, and never an earlier stack that reused the
// branch name.
func TestLandedStack(t *testing.T) {
	t.Parallel()
	rev := func(e landedEntry, uppers ...string) *store.Review {
		e.Rev.UppersAtLand = uppers
		return e.Rev
	}
	revs := []*store.Review{
		// An earlier stack on the same branch name, landed whole.
		rev(landed("R1", "a", 1, "2026-09-20T10:00:00Z", "L0")),
		rev(landed("R2", "a", 2, "2026-09-20T10:00:00Z", "L0")),
		// This stack: R5 landed alone under R6 and R7, which landed later.
		rev(landed("R7", "a", 2, "2026-09-26T11:00:00Z", "L2")),
		rev(landed("R5", "a", 1, "2026-09-26T10:00:00Z", "L1"), "R6", "R7"),
		rev(landed("R6", "a", 1, "2026-09-26T11:00:00Z", "L2")),
	}
	ids := func(rs []*store.Review) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.ReviewID)
		}
		return out
	}
	for _, id := range []string{"R5", "R6", "R7"} {
		if got := ids(store.LandedStack(revs, id)); !slices.Equal(got, []string{"R5", "R6", "R7"}) {
			t.Errorf("store.LandedStack(%s) = %v, want [R5 R6 R7]", id, got)
		}
	}
	if got := ids(store.LandedStack(revs, "R2")); !slices.Equal(got, []string{"R1", "R2"}) {
		t.Errorf("store.LandedStack(R2) = %v, want [R1 R2]", got)
	}
	if got := store.LandedStack(revs, "R9"); got != nil {
		t.Errorf("store.LandedStack(R9) = %v, want nil", ids(got))
	}
}

func TestReviewBrowseRev(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		agg  aggregate.Aggregate
		want string
	}{
		{"open browses the branch", aggregate.Aggregate{Status: store.StatusOpen, LandedCommitSHA: "aaa"}, ""},
		// A lane has no branch the tree can name.
		{"an open lane browses the tip", aggregate.Aggregate{Status: store.StatusOpen, BranchName: "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix"}, "tip"},
		{"landed browses the landed commit", aggregate.Aggregate{Status: store.StatusLanded, LandedCommitSHA: "aaa"}, "aaa"},
		{"landed without a recorded commit browses the tip", aggregate.Aggregate{Status: store.StatusLanded}, "tip"},
		{"abandoned browses the tip", aggregate.Aggregate{Status: store.StatusAbandoned}, "tip"},
	}
	for _, c := range cases {
		if got := reviewBrowseRev(&c.agg, "tip"); got != c.want {
			t.Errorf("%s: reviewBrowseRev = %q, want %q", c.name, got, c.want)
		}
	}
}

type fakeReverts map[string]autorevert.Reverted

func (f fakeReverts) RevertedReview(_ context.Context, _, _, reviewID string) (autorevert.Reverted, bool, error) {
	r, ok := f[reviewID]
	return r, ok, nil
}

func TestReviewReverted(t *testing.T) {
	t.Parallel()
	s := &Server{}
	if got := s.reviewReverted(context.Background(), "dev", "sandbox", "R5"); got != nil {
		t.Fatalf("no store wired: %+v", got)
	}
	at := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	s.opts.Reverts = fakeReverts{"R5": {ReviewID: "R5", RevertReviewID: "R9", BaseBranch: "main", RedSHA: "abc1234567890",
		Checks: []autorevert.CheckRun{{Name: "build", URL: "https://ci.example/1"}}, At: at}}
	if got := s.reviewReverted(context.Background(), "dev", "sandbox", "R6"); got != nil {
		t.Fatalf("a review the server did not revert: %+v", got)
	}
	got := s.reviewReverted(context.Background(), "dev", "sandbox", "R5")
	if got == nil || got.RevertURL != "/dev/sandbox/reviews/R9" || got.CommitURL != "/dev/sandbox/commit/abc1234567890" ||
		got.Branch != "main" || got.At != "2026-10-17T12:00:00Z" || len(got.Checks) != 1 || got.Checks[0].URL != "https://ci.example/1" {
		t.Fatalf("reviewReverted = %+v", got)
	}
}
