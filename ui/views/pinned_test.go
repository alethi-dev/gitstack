package views_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestPinnedTileStatusWord: an owner tile spells out only "needs your
// review". CI failing and ready already show on the chip, so the tile adds
// no word for them; in particular a stack ready because the policy needs
// no LGTM never reads "approved".
func TestPinnedTileStatusWord(t *testing.T) {
	tile := func(name, status, checks string, lgtms int) views.PinnedTile {
		review := views.RepoHomeReview{ReviewID: "R1", Title: "title " + name, URL: "/dev/" + name + "/reviews/R1",
			Status: "open", CheckState: checks, HasLGTM: status != views.DashboardStackNeedsYou, LGTMs: lgtms}
		return views.PinnedTile{Name: name, URL: "/dev/" + name, OpenReviews: 1, Attention: &views.PinnedAttention{
			Stack:  views.RepoHomeBranchGroup{BranchName: "b", Active: true, OpenReviewCount: 1, Reviews: []views.RepoHomeReview{review}},
			Status: status, URL: review.URL,
		}}
	}
	section := views.PinnedSection{Owner: true, Action: "/pins", Max: 6, Tiles: []views.PinnedTile{
		tile("needs", views.DashboardStackNeedsYou, "success", 0),
		tile("failing", views.DashboardStackFailing, "failure", 1),
		tile("ready", views.DashboardStackReady, "success", 1),
		tile("nolgtm", views.DashboardStackReady, "", 0),
	}}
	var buf bytes.Buffer
	if err := views.PinnedOwnerSection(section).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	page := htmltest.Parse(t, buf.String())
	page.One(`[data-pinned-repo="needs"]`).AssertText(`[data-pinned-needs-you]`, "needs your review")
	for _, name := range []string{"failing", "ready", "nolgtm"} {
		line := `[data-pinned-repo="` + name + `"] [data-pinned-line="attention"]`
		page.One(line).AssertNone(`[data-pinned-needs-you]`)
		// The line is the chip and the title; the chip's sr-only label is
		// the only status text.
		if n := page.Count(line + ` > span`); n != 2 {
			t.Errorf("%s status line has %d spans; want chip and title", name, n)
		}
	}
}
