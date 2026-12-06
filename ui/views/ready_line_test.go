package views_test

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

// tagline is a four-review stack, base first, with the ready line through
// R13: R12 and R13 ready, R14 and R15 drafts.
func tagline() []views.OpenReviewRow {
	return []views.OpenReviewRow{
		{ReviewID: "R12", Status: "open", Title: "schema", Ready: true, PositionInStack: 1, StackSize: 4},
		{ReviewID: "R13", Status: "open", Title: "api", Ready: true, PositionInStack: 2, StackSize: 4},
		{ReviewID: "R14", Status: "open", Title: "web", PositionInStack: 3, StackSize: 4},
		{ReviewID: "R15", Status: "open", Title: "docs", PositionInStack: 4, StackSize: 4},
	}
}

// taglineOverview is the tagline stack as the stack overview lists it.
func taglineOverview(rows []views.OpenReviewRow, canSet bool) views.StackOverviewData {
	d := views.StackOverviewData{
		Namespace: "acme", Name: "api", BranchName: "tagline", BaseBranch: "main", HasManifest: true,
		ReadyLine: true, CanSetReady: canSet,
	}
	for _, r := range rows {
		d.Reviews = append(d.Reviews, views.StackOverviewReview{Row: r, Chip: "need", Patchset: 1})
	}
	return d
}

func TestStackOverviewDraftRowsAndReadyControls(t *testing.T) {
	doc := renderStackOverview(t, taglineOverview(tagline(), true))

	rows := doc.All(`[data-testid="stack-overview-row"]`)
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(rows))
	}
	for i, r := range rows {
		_, draft := r.LookupAttr("data-draft")
		if want := i >= 2; draft != want {
			t.Errorf("%s draft = %v, want %v", r.Attr("data-review-id"), draft, want)
		}
		if dashed := strings.Contains(r.Attr("class"), "is-draft"); dashed != draft {
			t.Errorf("%s is-draft = %v, want %v", r.Attr("data-review-id"), dashed, draft)
		}
		btn := r.One(`[data-ready-move]`)
		if btn.Attr("data-ready-repo") != "acme/api" || btn.Attr("data-ready-review") != r.Attr("data-review-id") {
			t.Errorf("%s move button aims at %s %s", r.Attr("data-review-id"), btn.Attr("data-ready-repo"), btn.Attr("data-ready-review"))
		}
		label, ready := "Back to draft", "false"
		if draft {
			label, ready = "Ready through here", "true"
		}
		if got := strings.TrimSpace(btn.Text()); got != label || btn.Attr("data-ready") != ready {
			t.Errorf("%s button = %q ready=%s, want %q ready=%s", r.Attr("data-review-id"), got, btn.Attr("data-ready"), label, ready)
		}
	}
	if got := doc.Count(`[data-testid="stack-overview-draft"]`); got != 2 {
		t.Errorf("draft tags = %d, want 2", got)
	}
	// A button never sits inside a row's link.
	doc.AssertNone(`.c__so-link [data-ready-move]`)
	doc.AssertText(`#so-reviews .review-comments-counts`, "4 open · 2 ready")
	doc.Assert(`#so-reviews[data-ready-region] [data-testid="stack-overview-reviews"]`, `#rv-rail-stack[data-ready-region]`)
	doc.AssertText(`[data-testid="review-stack-ready-count"]`, "2 of 4 ready")
	if strings.Contains(doc.HTML(), "below") {
		t.Error("the stack overview says below; the base is listed first, so its controls say here")
	}
}

func TestStackOverviewReadyControlsNeedTheRight(t *testing.T) {
	doc := renderStackOverview(t, taglineOverview(tagline(), false))
	doc.AssertNone(`[data-ready-move]`)
	if got := doc.Count(`[data-testid="stack-overview-draft"]`); got != 2 {
		t.Errorf("draft tags = %d, want 2", got)
	}
}

func TestStackOverviewReadyCounts(t *testing.T) {
	none := tagline()
	for i := range none {
		none[i].Ready = false
	}
	all := tagline()
	for i := range all {
		all[i].Ready = true
	}
	for _, tc := range []struct {
		rows []views.OpenReviewRow
		want string
	}{{none, "4 open · none ready"}, {all, "4 open · all ready"}} {
		doc := renderStackOverview(t, taglineOverview(tc.rows, false))
		doc.AssertText(`#so-reviews .review-comments-counts`, tc.want)
	}
}

func TestReviewRailDraftNodesAndReadyControls(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo: "acme/api", Namespace: "acme", Name: "api", ReviewID: "R14", PatchsetNum: 1, Status: "open",
		BranchName: "tagline", BaseBranch: "main",
		StackRows: tagline(), ReadyLine: true, CanSetReady: true,
	})
	doc.AssertText(`[data-testid="review-stack-ready-count"]`, "2 of 4 ready")
	items := doc.All(`.c__rv-stack .c__rv-stack-item[data-review-id]`)
	if len(items) != 4 {
		t.Fatalf("rail rows = %d, want 4", len(items))
	}
	for i, it := range items {
		draft := strings.Contains(it.Attr("class"), "is-draft")
		if want := i >= 2; draft != want {
			t.Errorf("%s is-draft = %v, want %v", it.Attr("data-review-id"), draft, want)
		}
	}
	if got := doc.Count(`[data-testid="review-stack-draft"]`); got != 2 {
		t.Errorf("draft statuses = %d, want 2", got)
	}
	btns := doc.All(`.c__rv-stack-row [data-ready-move]`)
	if len(btns) != 4 {
		t.Fatalf("rail move buttons = %d, want 4", len(btns))
	}
	if got := strings.TrimSpace(btns[1].Text()); got != "Back to draft" {
		t.Errorf("R13 button = %q", got)
	}
	if got := strings.TrimSpace(btns[3].Text()); got != "Ready through here" {
		t.Errorf("R15 button = %q", got)
	}
	// A button never sits inside a row's link.
	doc.AssertNone(`.c__rv-stack-item [data-ready-move]`)
}

func TestReviewRailWithoutTheLineDrawsNoDrafts(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo: "acme/api", Namespace: "acme", Name: "api", ReviewID: "R14", PatchsetNum: 1, Status: "open",
		BranchName: "tagline", BaseBranch: "main", StackRows: tagline(), CanSetReady: true,
	})
	doc.AssertNone(`.is-draft`, `[data-ready-move]`, `[data-testid="review-stack-ready-count"]`)
}
