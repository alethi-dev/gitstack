package views_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func renderStackOverview(t *testing.T, d views.StackOverviewData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	if err := views.StackOverview(d).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	return htmltest.Parse(t, buf.String())
}

// TestStackOverviewRows pins a review row: an open review shows its open
// threads, its summary as text and a chip that opens its land gates card; a
// landed review shows its chip alone, with no card and no summary.
func TestStackOverviewRows(t *testing.T) {
	t.Parallel()
	doc := renderStackOverview(t, views.StackOverviewData{
		Namespace: "joel", Name: "gitstack", BranchName: "add-auth", BaseBranch: "main", HasManifest: true,
		Reviews: []views.StackOverviewReview{
			{Row: views.OpenReviewRow{ReviewID: "R3", Title: "auth: users", Status: "landed"}, Chip: "landed", Summary: "Users table."},
			{Row: views.OpenReviewRow{ReviewID: "R4", Title: "auth: sessions", Status: "open"}, Chip: "need", Patchset: 2, OpenThreads: 3, Summary: "Adds sessions."},
		},
		Next: "R4", NextLabel: "Review R4",
	})
	rows := doc.All(`[data-testid="stack-overview-row"]`)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	landed, open := rows[0], rows[1]

	if got := landed.Attr("class"); got != "c__so-item is-landed" {
		t.Errorf("landed row class = %q", got)
	}
	landed.AssertText(`.c__rv-chip[data-state="landed"] .word`, "Landed")
	landed.AssertNone(`button`, `.c__so-card`, `.s`, `.th`)

	open.AssertText(`.th`, "3")
	open.AssertText(`.s`, "Adds sessions.")
	open.AssertText(`button[aria-describedby="so-card-R4"] .c__rv-chip[data-state="need"] .word`, "Needs LGTM")
	open.Assert(`.c__so-card#so-card-R4[role="tooltip"]`)

	doc.AssertText(`[data-testid="stack-overview-next"][href="/joel/gitstack/reviews/R4"]`, "Review R4")
	doc.AssertText(`[data-testid="stack-overview-ribbon"] .c__rv-pos`, "1 landed · 1 open")
}
