package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func renderReviewPage(t *testing.T, data views.ReviewPageData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	if err := views.Review(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return htmltest.Parse(t, buf.String())
}

// TestReviewPageLandedStrip pins the strip under a landed review's title:
// time, lander, landed commit, how many reviews landed with it, and the way
// into History; a legacy review leaves out who landed it and the others.
func TestReviewPageLandedStrip(t *testing.T) {
	base := views.ReviewPageData{
		Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox",
		ReviewID: "R5", PatchsetNum: 1, Status: "landed", Title: "land targets",
	}
	renderReviewPage(t, base).AssertNone(`[data-testid="review-landed-strip"]`)

	full := base
	full.Landed = &views.ReviewLanded{
		When: "Sep 26 11:56", At: "2026-09-26T11:56:00Z", WhenTitle: "Sat, Sep 26 2026 11:56 UTC",
		By:         views.HistoryPerson{Handle: "kai"},
		ShortSHA:   "f2ee80d9",
		CommitURL:  "/dev/sandbox/commit/f2ee80d9aaaa",
		Together:   []views.ReviewLandedPeer{{ReviewID: "R6", Title: "review bar", URL: "/dev/sandbox/reviews/R6"}},
		HistoryURL: "/dev/sandbox/history?day=2026-09-26T00%3A00%3A00Z#R5",
	}
	doc := renderReviewPage(t, full)
	strip := doc.One(`[data-testid="review-header"] [data-testid="review-landed-strip"]`)
	strip.AssertText(`time[datetime="2026-09-26T11:56:00Z"][data-history-stamp]`, "Sep 26 11:56")
	strip.AssertText(`a[href="/dev/sandbox/commit/f2ee80d9aaaa"]`, "f2ee80d9")
	strip.Assert(`[data-testid="review-landed-history"][href="/dev/sandbox/history?day=2026-09-26T00%3A00%3A00Z#R5"][hx-boost="false"]`)
	if got := strip.One(`[data-history-person]`).Text(); !strings.HasSuffix(got, "kai") {
		t.Errorf("strip lander = %q; want kai", got)
	}
	// R6 sits above R5 in no stack the page knows of, so it is just another
	// review; peers all below it read as such.
	strip.AssertText(`[data-testid="review-landed-together"]`, "with 1 other review")
	if text := strip.Text(); !strings.Contains(text, "f2ee80d9 · with 1 other review") {
		t.Errorf("strip text = %q", text)
	}
	below := full
	below.StackRows = []views.OpenReviewRow{{ReviewID: "R3"}, {ReviewID: "R4"}, {ReviewID: "R5"}}
	below.Landed = &views.ReviewLanded{ShortSHA: "f2ee80d9", CommitURL: "/c", HistoryURL: "/h", Together: []views.ReviewLandedPeer{{ReviewID: "R4"}, {ReviewID: "R3"}}}
	renderReviewPage(t, below).AssertText(`[data-testid="review-landed-together"]`, "with the 2 reviews below it")
	doc.Assert(`script[src^="/static/history.js"]`)
	if strings.Contains(doc.HTML(), "—") {
		t.Errorf("landed strip carries an em dash")
	}

	legacy := base
	legacy.Landed = &views.ReviewLanded{
		When: "Sep 26 11:56", At: "2026-09-26T11:56:00Z",
		ShortSHA: "f2ee80d9", CommitURL: "/dev/sandbox/commit/f2ee80d9aaaa",
		HistoryURL: "/dev/sandbox/history#R5",
	}
	strip = renderReviewPage(t, legacy).One(`[data-testid="review-landed-strip"]`)
	strip.AssertNone(`[data-history-person]`)
	for _, s := range []string{" by", " with "} {
		if strings.Contains(strip.Text(), s) {
			t.Errorf("legacy strip has %q: %q", s, strip.Text())
		}
	}
}

// TestReviewPageLandedStackRail pins the rail of a fully landed stack, whose
// branch and manifest are gone: every review of the stack is listed as
// landed, with the open review marked current.
func TestReviewPageLandedStackRail(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox",
		ReviewID: "R3", PatchsetNum: 1, Status: "landed", BaseBranch: "main",
		StackRows: []views.OpenReviewRow{
			{ReviewID: "R1", Title: "one", Status: "landed", LatestPatchset: 1},
			{ReviewID: "R2", Title: "two", Status: "landed", LatestPatchset: 2},
			{ReviewID: "R3", Title: "three", Status: "landed", LatestPatchset: 1},
		},
	})
	stack := doc.One(`nav[aria-label="Stack reviews"]`)
	stack.AssertText(`[data-testid="review-stack-base"]`, "main base")
	if got := stack.Count(`a.is-landed[data-review-id]`); got != 3 {
		t.Errorf("landed stack rows = %d, want 3", got)
	}
	stack.Assert(`a[data-review-id="R2"][href="/dev/sandbox/reviews/R2"]`)
	stack.Assert(`a[data-review-id="R3"][aria-current="page"]`)
	if strings.Contains(doc.Text(), "No branch manifest") {
		t.Error("landed stack rail shows the no-manifest empty state")
	}
}

// TestReviewPageRevertedStrip pins the strip under the landed strip of a
// review the server reverted: when, the revert review, and which checks
// failed on which base commit. A landed review the server did not revert
// shows none.
func TestReviewPageRevertedStrip(t *testing.T) {
	data := views.ReviewPageData{
		Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox",
		ReviewID: "R5", PatchsetNum: 1, Status: "landed", Title: "land targets",
		Landed: &views.ReviewLanded{When: "Sep 26 11:56", At: "2026-09-26T11:56:00Z", HistoryURL: "/dev/sandbox/history"},
	}
	renderReviewPage(t, data).AssertNone(`[data-testid="review-reverted-strip"]`)

	data.Landed.Reverted = &views.ReviewReverted{
		When: "Sep 26 12:20", At: "2026-09-26T12:20:00Z",
		RevertID: "R9", RevertURL: "/dev/sandbox/reviews/R9",
		Branch: "main", ShortSHA: "abc1234567", CommitURL: "/dev/sandbox/commit/abc1234567ff",
		Checks: []views.ReviewRevertedCheck{{Name: "build", URL: "https://ci.example/run/1"}, {Name: "lint"}},
	}
	doc := renderReviewPage(t, data)
	strip := doc.One(`[data-testid="review-header"] [data-testid="review-reverted-strip"]`)
	strip.AssertText(`time[datetime="2026-09-26T12:20:00Z"][data-history-stamp]`, "Sep 26 12:20")
	strip.AssertText(`[data-testid="review-reverted-revert"][href="/dev/sandbox/reviews/R9"]`, "R9")
	strip.AssertText(`a[href="https://ci.example/run/1"][rel="noopener noreferrer"]`, "build")
	strip.AssertText(`a[href="/dev/sandbox/commit/abc1234567ff"]`, "abc1234567")
	text := strings.Join(strings.Fields(strip.Text()), " ")
	for _, want := range []string{"Reverted", "by auto-revert", "in R9", "lint failed on main at abc1234567"} {
		if !strings.Contains(text, want) {
			t.Errorf("strip text %q is missing %q", text, want)
		}
	}
	if strings.Contains(doc.HTML(), "—") {
		t.Errorf("reverted strip carries an em dash")
	}
}
