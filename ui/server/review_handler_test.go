package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestPRReviewIsNoise(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rv   githubinbound.PRReview
		want bool
	}{
		{"empty commented wrapper", githubinbound.PRReview{State: "commented", Body: ""}, true},
		{"whitespace commented wrapper", githubinbound.PRReview{State: "commented", Body: "  \n\t"}, true},
		{"commented with overview body", githubinbound.PRReview{State: "commented", Body: "overview"}, false},
		{"bare approval", githubinbound.PRReview{State: "approved", Body: ""}, false},
		{"bare changes requested", githubinbound.PRReview{State: "changes_requested", Body: ""}, false},
		{"bare dismissed", githubinbound.PRReview{State: "dismissed", Body: ""}, false},
		{"deleted", githubinbound.PRReview{State: "approved", Deleted: true}, true},
		{"no state", githubinbound.PRReview{State: "", Body: "x"}, true},
	}
	for _, tc := range cases {
		if got := prReviewIsNoise(tc.rv); got != tc.want {
			t.Errorf("%s: prReviewIsNoise = %v; want %v", tc.name, got, tc.want)
		}
	}
}

func TestReviewCommentLinksOnlyIncludesVisibleDiffComments(t *testing.T) {
	t.Parallel()
	files := []components.FileListRow{{Path: "a.go"}}
	comments := []aggregate.Comment{
		{
			CommentID: "active",
			Author:    aggregate.Identity{Handle: "dev"},
			Anchor:    ops.Anchor{Kind: ops.AnchorLine, File: "a.go", StartLine: 5, EndLine: 5},
			Display:   &diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "a.go", StartLine: 5, EndLine: 5},
		},
		{
			CommentID: "other-file",
			Author:    aggregate.Identity{Handle: "dev"},
			Anchor:    ops.Anchor{Kind: ops.AnchorLine, File: "b.go", StartLine: 5, EndLine: 5},
			Display:   &diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "b.go", StartLine: 5, EndLine: 5},
		},
		{
			CommentID: "outdated",
			Author:    aggregate.Identity{Handle: "dev"},
			Anchor:    ops.Anchor{Kind: ops.AnchorLine, File: "a.go", StartLine: 6, EndLine: 6},
			Display:   &diffmap.DisplayPosition{Status: diffmap.StatusOutdated, File: "a.go", StartLine: 6, EndLine: 6},
		},
		{
			CommentID: "reply",
			ParentID:  "active",
			Author:    aggregate.Identity{Handle: "dev"},
			Anchor:    ops.Anchor{Kind: ops.AnchorLine, File: "a.go", StartLine: 5, EndLine: 5},
			Display:   &diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "a.go", StartLine: 5, EndLine: 5},
		},
		{
			CommentID: "review",
			Author:    aggregate.Identity{Handle: "dev"},
			Anchor:    ops.Anchor{Kind: ops.AnchorReview},
		},
	}

	got := reviewCommentLinks(comments, files)
	if len(got) != 2 {
		t.Fatalf("len(reviewCommentLinks) = %d; want 2: %#v", len(got), got)
	}
	if got[0].Label != "a.go:5" || got[0].Path != "a.go" || got[0].Href != "#comment-active" {
		t.Fatalf("first link = %#v; want a.go inline thread link", got[0])
	}
	if got[1].Label != "Review" || got[1].Href != "#comment-review" {
		t.Fatalf("second link = %#v; want per-thread review-wide link", got[1])
	}
}

func TestReviewCommentLinksLabelOldSide(t *testing.T) {
	t.Parallel()
	files := []components.FileListRow{{Path: "pkg/a.go"}}
	comments := []aggregate.Comment{{
		CommentID: "old",
		Author:    aggregate.Identity{Handle: "dev"},
		Anchor:    ops.Anchor{Kind: ops.AnchorLine, File: "pkg/a.go", StartLine: 3, EndLine: 3, Side: ops.SideOld},
		Display:   &diffmap.DisplayPosition{Status: diffmap.StatusActive, File: "pkg/a.go", StartLine: 3, EndLine: 3, Side: "old"},
	}}
	got := reviewCommentLinks(comments, files)
	if len(got) != 1 || got[0].Label != "a.go:3 (old)" {
		t.Fatalf("links = %#v; want one labeled a.go:3 (old)", got)
	}
	st := stackThreadLink("acme", "site", aggregate.StackThread{
		CommentID: "s", ReviewID: "R2",
		Anchor: ops.Anchor{Kind: ops.AnchorLine, File: "pkg/a.go", StartLine: 7, EndLine: 7, Side: ops.SideOld},
	})
	if st.Label != "a.go:7 (old)" {
		t.Errorf("stack thread label = %q; want a.go:7 (old)", st.Label)
	}
}

func TestOldSideBaseOnlyForTheDefaultBase(t *testing.T) {
	t.Parallel()
	if got := oldSideBase(ReviewDiffBase{Key: "parent", BaseSHA: "abc", IsDefault: true}); got != "abc" {
		t.Errorf("default base: %q; want abc", got)
	}
	if got := oldSideBase(ReviewDiffBase{Key: "patchset:1", BaseSHA: "def"}); got != "" {
		t.Errorf("other base: %q; want none", got)
	}
}

func TestReviewLandStackCount(t *testing.T) {
	t.Parallel()
	rows := []views.OpenReviewRow{
		{ReviewID: "R1", Status: "landed"},
		{ReviewID: "R2", Status: "open"},
		{ReviewID: "R3", Status: "open"},
		{ReviewID: "R4", Status: "open"},
	}
	for _, tc := range []struct {
		id   string
		want int
	}{{"R2", 1}, {"R4", 3}, {"R1", 0}, {"R9", 0}} {
		if got := reviewLandStackCount(rows, tc.id); got != tc.want {
			t.Errorf("reviewLandStackCount(%s) = %d; want %d", tc.id, got, tc.want)
		}
	}
}

// The rail's per-row LGTM pill and the page's has-lgtm class claim an LGTM, so
// they need one: meeting a policy that asks for none (no policy file) is
// not enough, and an LGTM short of the policy is not either.
func TestReviewLGTMMarkersNeedAnLGTM(t *testing.T) {
	t.Parallel()
	rows := []views.OpenReviewRow{
		{ReviewID: "R1", Status: "open"}, // policy needs none, nobody approved
		{ReviewID: "R2", Status: "open"}, // approved with an LGTM
		{ReviewID: "R3", Status: "open"}, // one LGTM, policy wants two
		{ReviewID: "R4", Status: "landed"},
	}
	markApprovedStackRows(rows,
		map[string]bool{"R1": true, "R2": true, "R3": false, "R4": true},
		map[string]int{"R1": 0, "R2": 1, "R3": 1, "R4": 1})
	for i, want := range []bool{false, true, false, false} {
		if rows[i].Approved != want {
			t.Errorf("%s pill = %v; want %v", rows[i].ReviewID, rows[i].Approved, want)
		}
	}

	for _, tc := range []struct {
		name string
		agg  aggregate.Aggregate
		want bool
	}{
		{"policy needs none, no LGTM", aggregate.Aggregate{Approval: &aggregate.Approval{Approved: true}}, false},
		{"approved with an LGTM", aggregate.Aggregate{Approval: &aggregate.Approval{Approved: true, LGTMs: 1}}, true},
		{"LGTM short of the policy", aggregate.Aggregate{Approval: &aggregate.Approval{LGTMs: 1, LGTMsNeeded: 2}}, false},
		{"closed with an active LGTM", aggregate.Aggregate{LGTMs: []aggregate.LGTM{{Status: "active"}}}, true},
		{"closed without one", aggregate.Aggregate{}, false},
	} {
		if got := reviewApproved(&tc.agg); got != tc.want {
			t.Errorf("%s: reviewApproved = %v; want %v", tc.name, got, tc.want)
		}
	}
}
