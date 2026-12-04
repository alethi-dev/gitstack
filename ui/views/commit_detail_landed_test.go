package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestCommitDetailLandedLine pins the commit page's "Landed via" line with
// approvers and a recorded lander.
func TestCommitDetailLandedLine(t *testing.T) {
	data := views.CommitDetailData{
		Namespace: "dev", Name: "sandbox", SHA: "f2ee80d9aaaa", ShortSHA: "f2ee80d",
		HistoryURL: "/dev/sandbox/history/commits",
		Landed: &views.CommitLanded{
			ReviewID: "R5", ReviewURL: "/dev/sandbox/reviews/R5", Branch: "land-mid-stack",
			Approvers: []string{"kai", "sam"},
			By:        views.HistoryPerson{Handle: "grindlemire"},
			When:      "Sep 26 11:56", At: "2026-09-26T11:56:00Z",
			HistoryURL: "/dev/sandbox/history?day=2026-09-26T00%3A00%3A00Z#R5",
		},
	}
	var buf bytes.Buffer
	if err := views.CommitDetail(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := htmltest.Parse(t, buf.String())
	landed := doc.One(`[data-testid="commit-landed"]`)
	landed.AssertText(`a[href="/dev/sandbox/reviews/R5"]:not([data-testid])`, "R5")
	landed.AssertText(`time[datetime="2026-09-26T11:56:00Z"][data-history-stamp]`, "Sep 26 11:56")
	doc.AssertText(`a[href="/dev/sandbox/history/commits"]`, "History")
	if got := landed.One(`[data-history-person]`).Text(); !strings.HasSuffix(got, "grindlemire") {
		t.Errorf("lander = %q; want grindlemire", got)
	}
	for _, want := range []string{"land-mid-stack", "approved by kai, sam"} {
		if !strings.Contains(landed.Text(), want) {
			t.Errorf("landed line %q missing %q", landed.Text(), want)
		}
	}
	doc.AssertNone(`[data-testid="commit-nav"]`)
}
