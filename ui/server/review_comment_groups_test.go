package server

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestReviewCommentGroupsStackWide(t *testing.T) {
	t.Parallel()
	agg := &aggregate.Aggregate{
		ReviewID: "R2",
		Title:    "current slice",
		StackThreads: []aggregate.StackThread{
			{
				CommentID: "c-inline", ReviewID: "R1", ReviewTitle: "first slice",
				Author: aggregate.Identity{Handle: "alice"},
				Anchor: ops.Anchor{Kind: ops.AnchorLine, File: "pkg/a.go", StartLine: 7},
			},
			{
				CommentID: "c-review", ReviewID: "R1", ReviewTitle: "first slice",
				Author:   aggregate.Identity{Handle: "bob"},
				Anchor:   ops.Anchor{Kind: ops.AnchorReview},
				Resolved: true,
			},
		},
	}
	stackRows := []views.OpenReviewRow{
		{ReviewID: "R1", Title: "first slice"},
		{ReviewID: "R2", Title: "current slice"},
	}
	currentLinks := []views.ReviewCommentLink{{Label: "Review", Author: "carol", Href: "#comment-c-local"}}

	groups := reviewCommentGroups("acme", "site", agg, stackRows, currentLinks)
	if len(groups) != 2 {
		t.Fatalf("len(groups) = %d; want 2: %#v", len(groups), groups)
	}

	r1 := groups[0]
	if r1.ReviewID != "R1" || r1.IsCurrent || r1.Href != "/acme/site/reviews/R1" {
		t.Errorf("group 0 = %+v; want sibling R1 with review href", r1)
	}
	if len(r1.Links) != 2 {
		t.Fatalf("R1 links = %#v; want 2", r1.Links)
	}
	if r1.Links[0].Href != "/acme/site/reviews/R1#comment-c-inline" || r1.Links[0].Label != "a.go:7" ||
		r1.Links[0].Path != "pkg/a.go" || r1.Links[0].ReviewID != "R1" || r1.Links[0].Author != "alice" {
		t.Errorf("inline link = %+v; want cross-review href + basename:line label", r1.Links[0])
	}
	if r1.Links[1].Status != "resolved" || r1.Links[1].Label != "Review" {
		t.Errorf("review-wide link = %+v; want resolved review-wide", r1.Links[1])
	}

	r2 := groups[1]
	if !r2.IsCurrent || r2.Href != "" || len(r2.Links) != 1 || r2.Links[0].Href != "#comment-c-local" {
		t.Errorf("group 1 = %+v; want current review with in-page links", r2)
	}
}

// A stack whose siblings carry no threads keeps the flat single-review rail.
func TestReviewCommentGroupsNilWithoutSiblingThreads(t *testing.T) {
	t.Parallel()
	agg := &aggregate.Aggregate{ReviewID: "R2", Title: "current"}
	stackRows := []views.OpenReviewRow{{ReviewID: "R1"}, {ReviewID: "R2"}}
	links := []views.ReviewCommentLink{{Label: "Review", Href: "#comment-x"}}
	if groups := reviewCommentGroups("acme", "site", agg, stackRows, links); groups != nil {
		t.Fatalf("groups = %#v; want nil", groups)
	}
}

// Reviews without discussion produce no group: a landed/no-thread review in
// the stack nav is skipped, and a current review with no links of its own
// disappears too — the rail then counts sibling links only.
func TestReviewCommentGroupsSkipsEmptyGroups(t *testing.T) {
	t.Parallel()
	agg := &aggregate.Aggregate{
		ReviewID: "R2",
		Title:    "current",
		StackThreads: []aggregate.StackThread{
			{CommentID: "c1", ReviewID: "R1", ReviewTitle: "first", Anchor: ops.Anchor{Kind: ops.AnchorReview}},
		},
	}
	stackRows := []views.OpenReviewRow{
		{ReviewID: "R0", Title: "landed earlier", Status: "landed"},
		{ReviewID: "R1", Title: "first"},
		{ReviewID: "R2", Title: "current"},
	}
	groups := reviewCommentGroups("acme", "site", agg, stackRows, nil)
	if len(groups) != 1 || groups[0].ReviewID != "R1" || len(groups[0].Links) != 1 {
		t.Fatalf("groups = %#v; want only R1's group", groups)
	}
}

// Reviews absent from the stack nav (missing manifest rows) still surface:
// the current review leads, siblings follow in StackThreads order.
func TestReviewCommentGroupsWithoutStackRows(t *testing.T) {
	t.Parallel()
	agg := &aggregate.Aggregate{
		ReviewID: "R2",
		Title:    "current",
		StackThreads: []aggregate.StackThread{
			{CommentID: "c1", ReviewID: "R1", ReviewTitle: "first", Anchor: ops.Anchor{Kind: ops.AnchorReview}},
		},
	}
	links := []views.ReviewCommentLink{{Label: "Review", Href: "#comment-x"}}
	groups := reviewCommentGroups("acme", "site", agg, nil, links)
	if len(groups) != 2 || !groups[0].IsCurrent || groups[1].ReviewID != "R1" {
		t.Fatalf("groups = %#v; want [current R2, sibling R1]", groups)
	}
}

func TestCommentSnippet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ body, want string }{
		{"Looks good overall.\n\nSecond paragraph.", "Looks good overall."},
		{"\n\n  ## Heading here  ", "Heading here"},
		{"> quoted **bold** and `code`", "quoted bold and code"},
		{"- see [the docs](https://example.com) first", "see the docs first"},
		{"```go\nfunc x() {}\n```\nafter the fence", "after the fence"},
		{"", ""},
	} {
		if got := commentSnippet(tc.body); got != tc.want {
			t.Errorf("commentSnippet(%q) = %q; want %q", tc.body, got, tc.want)
		}
	}
}

func TestCommentWhereLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path          string
		line, endLine int
		want          string
	}{
		{"ui/views/repo.templ", 142, 0, "repo.templ:142"},
		{"ui/views/repo.templ", 142, 142, "repo.templ:142"},
		{"ui/views/repo.templ", 142, 150, "repo.templ:142-150"},
		{"README.md", 0, 0, "README.md"},
		{"", 0, 0, "Review"},
	} {
		if got := commentWhereLabel(tc.path, tc.line, tc.endLine); got != tc.want {
			t.Errorf("commentWhereLabel(%q, %d, %d) = %q; want %q", tc.path, tc.line, tc.endLine, got, tc.want)
		}
	}
}

// The rail lists threads in page order: review-wide first, then by the diff's
// file order, then by line (the same order as the bar's thread jump).
func TestSortCommentLinksUsesPageOrder(t *testing.T) {
	t.Parallel()
	files := []components.FileListRow{{Path: "b.go"}, {Path: "a.go"}}
	links := []views.ReviewCommentLink{
		{Label: "a.go:3", Path: "a.go", Line: 3},
		{Label: "b.go:40", Path: "b.go", Line: 40},
		{Label: "Review"},
		{Label: "b.go:5", Path: "b.go", Line: 5},
	}
	sortCommentLinks(links, files)
	var got []string
	for _, l := range links {
		got = append(got, l.Label)
	}
	want := []string{"Review", "b.go:5", "b.go:40", "a.go:3"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v; want %v", got, want)
	}
}
