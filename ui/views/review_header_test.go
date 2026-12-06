package views_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/views"
)

// ribbonData is a three-review stack viewed at its middle review.
func ribbonData() views.ReviewPageData {
	return views.ReviewPageData{
		Repo:        "joel/gitstack",
		Namespace:   "joel",
		Name:        "gitstack",
		ReviewID:    "R2",
		PatchsetNum: 1,
		Title:       "auth: session store",
		Status:      "open",
		BranchName:  "add-auth",
		StackRows: []views.OpenReviewRow{
			{ReviewID: "R1", Title: "auth: model", Status: "landed"},
			{ReviewID: "R2", Title: "auth: session store", Status: "open", Approved: true},
			{ReviewID: "R3", Title: "auth: login UI", Status: "open", NeedsLGTM: true},
			{ReviewID: "R4", Title: "auth: old idea", Status: "abandoned"},
			{ReviewID: "R5", Title: "auth: docs", Status: "open"},
		},
	}
}

// TestReviewRibbon pins the header's stack ribbon: the stack's name links
// to its branch, one segment per review bottom to top with its state and a
// link to its bare review URL, the viewed one marked current, and the
// position.
func TestReviewRibbon(t *testing.T) {
	doc := renderReviewPage(t, ribbonData())
	rib := doc.One(`#rv-header [data-testid="review-ribbon"]`)
	rib.AssertText(`a[data-testid="review-ribbon-stack"][href="/joel/gitstack/branches/add-auth"]`, "add-auth")
	rib.Assert(`.c__rv-rib-fit[style="--n:5"]`)
	segs := rib.All(`nav.c__rv-segs a`)
	if got := attrs(segs, "class"); !slices.Equal(got, []string{"is-landed", "is-ok is-current", "is-need", "is-abandoned", "is-open"}) {
		t.Errorf("segment classes = %q", got)
	}
	if got := attrs(segs, "href"); got[2] != "/joel/gitstack/reviews/R3" {
		t.Errorf("segment hrefs = %q", got)
	}
	if got := segs[2].Attr("aria-label"); got != "R3 auth: login UI, needs an LGTM" {
		t.Errorf("segment label = %q", got)
	}
	if segs[1].Attr("aria-current") != "page" {
		t.Errorf("current segment lacks aria-current")
	}
	rib.AssertText(`[data-testid="review-ribbon-position"]`, "2 of 5")
}

// TestReviewRibbonUnlistedReview: an abandoned review leaves the stack's
// manifest, so the rail no longer lists it; the ribbon still draws it,
// current, at its last position.
func TestReviewRibbonUnlistedReview(t *testing.T) {
	data := ribbonData()
	data.ReviewID, data.Title, data.Status, data.PositionInStack = "R9", "auth: gone", "abandoned", 2
	rib := renderReviewPage(t, data).One(`[data-testid="review-ribbon"]`)
	segs := rib.All(`nav.c__rv-segs a`)
	if len(segs) != 6 || segs[1].Attr("class") != "is-abandoned is-current" || segs[1].Attr("data-review-id") != "R9" {
		t.Errorf("segments = %q", attrs(segs, "class"))
	}
	rib.AssertText(`[data-testid="review-ribbon-position"]`, "2 of 6")
}

// TestReviewRibbonLaneAndUncovered: a contributor's lane names the stack in
// plain text, and the uncovered page ends the ribbon with a current striped
// segment and no position.
func TestReviewRibbonLaneAndUncovered(t *testing.T) {
	data := ribbonData()
	data.BranchName = "@robin/fix-typo"
	rib := renderReviewPage(t, data).One(`[data-testid="review-ribbon"]`)
	rib.AssertNone(`a[data-testid="review-ribbon-stack"]`)
	rib.Assert(`span[data-testid="review-lane"]`)

	data = ribbonData()
	data.IsUncovered = true
	data.ReviewID = "uncovered"
	data.Uncovered = views.UncoveredCommitSegment{BranchName: "add-auth", CommitCount: 3}
	rib = renderReviewPage(t, data).One(`[data-testid="review-ribbon"]`)
	segs := rib.All(`nav.c__rv-segs a`)
	last := segs[len(segs)-1]
	if last.Attr("class") != "is-uncovered is-current" || last.Attr("href") != "/joel/gitstack/branches/add-auth/uncovered" {
		t.Errorf("uncovered segment = %q %q", last.Attr("class"), last.Attr("href"))
	}
	rib.AssertNone(`[data-testid="review-ribbon-position"]`)
}

// TestReviewChip pins the status chip beside the title: the state the
// server computed for the bar, its words, every icon for the island to
// pick from, and Browse files beside the title; the uncovered page's chip
// counts commits.
func TestReviewChip(t *testing.T) {
	data := ribbonData()
	data.Chip = "need"
	doc := renderReviewPage(t, data)
	chip := doc.One(`#rv-header .c__rv-head > [data-testid="review-chip"]`)
	if chip.Attr("data-state") != "need" || chip.Attr("data-review-chip") != "R2" {
		t.Errorf("chip state = %q review = %q", chip.Attr("data-state"), chip.Attr("data-review-chip"))
	}
	if got := chip.Attr("aria-label"); got != "R2, Needs LGTM" {
		t.Errorf("chip label = %q", got)
	}
	if n := chip.Count(`.c__rv-chip-ico svg`); n != 10 {
		t.Errorf("chip icons = %d, want 10", n)
	}
	chip.AssertText(`[data-chip-word]`, "Needs LGTM")
	// The id moves out of the chip, before the title.
	doc.AssertText(`#rv-header h1 .c__rv-tid[data-testid="review-id"]`, "R2")
	doc.AssertText(`.c__rv-head > a.gs-btn[data-testid="review-browse-files"][href="/joel/gitstack/tree/add-auth/"]`, "Browse files")

	// The states whose word is the bar's headline say it.
	data.Chip, data.ChipWord = "errored", "2 checks errored"
	errored := renderReviewPage(t, data).One(`[data-testid="review-chip"]`)
	errored.AssertText(`[data-chip-word]`, "2 checks errored")
	if got := errored.Attr("aria-label"); got != "R2, 2 checks errored" {
		t.Errorf("errored chip label = %q", got)
	}
	data.ChipWord = ""

	data.Chip = ""
	data.Status = "landed"
	if got := renderReviewPage(t, data).One(`[data-testid="review-chip"]`).Attr("data-state"); got != "landed" {
		t.Errorf("fallback chip state = %q, want landed", got)
	}

	data = ribbonData()
	data.IsUncovered = true
	data.Uncovered = views.UncoveredCommitSegment{BranchName: "add-auth", CommitCount: 3}
	doc = renderReviewPage(t, data)
	chip = doc.One(`[data-testid="review-chip"]`)
	if chip.Attr("data-state") != "uncovered" {
		t.Errorf("uncovered chip state = %q", chip.Attr("data-state"))
	}
	chip.AssertText(`[data-chip-word]`, "3 commits")
	doc.AssertNone(`h1 .c__rv-tid`)
	doc.AssertNone(`[data-testid="review-browse-files"]`)
}

// TestReviewDescription pins the review's own description under the meta
// row: rendered HTML, the CSS-only clamp only when asked, and nothing at
// all when the commits carry no body.
func TestReviewDescription(t *testing.T) {
	data := ribbonData()
	data.DescriptionHTML = "<p>Why it changes.</p>"
	desc := renderReviewPage(t, data).One(`#rv-header .c__rv-head > [data-testid="review-description"]`)
	desc.AssertText(`.c__rv-desc-body p`, "Why it changes.")
	desc.AssertNone(`input.c__rv-desc-toggle`, `.c__rv-desc-more`)

	data.DescriptionClamp = true
	desc = renderReviewPage(t, data).One(`[data-testid="review-description"]`)
	desc.Assert(`input#rv-desc-more.c__rv-desc-toggle[hx-preserve]`, `label[for="rv-desc-more"].c__rv-desc-more`)

	data.DescriptionHTML = ""
	renderReviewPage(t, data).AssertNone(`[data-testid="review-description"]`)
}

// TestReviewMetaPinnedPatchset: on an older pinned patchset the meta row
// keeps its age, and a notice row goes to the newest.
func TestReviewMetaPinnedPatchset(t *testing.T) {
	data := ribbonData()
	data.AuthorHandle = "dana"
	data.AuthorAvatarURL = "https://avatars.example/dana.png"
	data.PatchsetAge = "3d ago"
	meta := renderReviewPage(t, data).One(`[data-testid="review-meta"]`)
	meta.AssertText(`[data-testid="review-age"]`, "3d")
	meta.Assert(`.c__rv-av img[src="https://avatars.example/dana.png"][data-remove-on-error]`)

	data.Pinned, data.LatestPatchsetNum = true, 2
	data.Patchsets = []views.ReviewPatchsetRow{{Num: 1}, {Num: 2, Age: "11m ago"}}
	doc := renderReviewPage(t, data)
	// The meta row keeps the viewed patch's age; the newer patch is a
	// notice.
	doc.One(`[data-testid="review-meta"]`).AssertText(`[data-testid="review-age"]`, "3d")
	doc.AssertText(`[data-testid="review-notices"] a[data-testid="review-newer-patchset"][href="/joel/gitstack/reviews/R2"]`, "Go to patch 2")
}

// TestReviewMetaLGTMs: the meta row names who gave an LGTM, avatars then
// handles, whatever the chip says; none, no LGTM part.
func TestReviewMetaLGTMs(t *testing.T) {
	data := ribbonData()
	data.Chip = "failing"
	data.ActiveLGTMs = []views.ReviewLGTMRow{
		{Reviewer: views.ReviewIdentityRow{Handle: "rosa", AvatarURL: "https://avatars.example/rosa.png"}},
		{Reviewer: views.ReviewIdentityRow{Handle: "kai"}},
	}
	lgtm := renderReviewPage(t, data).One(`[data-testid="review-meta"] [data-testid="review-meta-lgtm"]`)
	lgtm.AssertText(`.who`, "rosa, kai")
	if n := lgtm.Count(`.avs .c__rv-av`); n != 2 {
		t.Errorf("avatars = %d, want 2", n)
	}
	lgtm.Assert(`.avs img[src="https://avatars.example/rosa.png"]`)

	data.ActiveLGTMs = nil
	renderReviewPage(t, data).AssertNone(`[data-testid="review-meta-lgtm"]`)
}

// TestReviewNotices pins the notice list: one contained list, rows in the
// order of who must act (the viewer, others, the record, then news), the
// abandon reason, and PR sync's Eject behind its menu with its confirm.
func TestReviewNotices(t *testing.T) {
	data := ribbonData()
	renderReviewPage(t, data).AssertNone(`[data-testid="review-notices"]`)

	data.Blocked = true
	data.VouchSelf = &views.ReviewVouchSelf{}
	data.Abandoned = &views.ReviewAbandoned{When: "Oct 3 11:56", At: "2026-10-03T11:56:00Z", Reason: "superseded by R9"}
	data.IsPRSynced, data.PRNumber, data.PRURL, data.CanEject = true, "42", "https://github.com/acme/x/pull/42", true
	data.Pinned, data.PatchsetNum, data.LatestPatchsetNum = true, 1, 2
	doc := renderReviewPage(t, data)
	list := doc.One(`#rv-header .c__rv-head > [data-testid="review-notices"]`)
	var got []string
	for _, row := range list.All(`.c__rv-notice`) {
		got = append(got, row.Attr("data-testid"))
	}
	want := []string{"review-blocked", "review-vouch-self", "review-abandoned-notice", "review-newer-notice", "pr-synced-banner"}
	if !slices.Equal(got, want) {
		t.Errorf("notice rows = %q, want %q", got, want)
	}
	list.AssertText(`[data-testid="review-abandoned-reason"]`, "· “superseded by R9”")
	pr := list.One(`[data-testid="pr-synced-banner"]`)
	pr.Assert(`a.gs-btn[href="https://github.com/acme/x/pull/42"]`)
	pr.Assert(`#rv-pop-pr[role="menu"] [data-testid="pr-eject"][data-api-post="/api/v1/repos/joel/gitstack/reviews/R2/eject"][data-confirm][data-confirm-danger]`)
	// The list sits right under the meta row, above the description.
	doc.Assert(`[data-testid="review-meta"] + [data-testid="review-notices"]`)
}

// TestReviewSticky pins the sticky strip: the chip (stamped like the
// header's), the id, the title and a mini ribbon with no link in it, swapped
// out of band by the header's refresh, and the marker where the header
// ends; none on the uncovered page.
func TestReviewSticky(t *testing.T) {
	data := ribbonData()
	data.Chip = "ready"
	doc := renderReviewPage(t, data)
	strip := doc.One(`#rv-sticky[aria-hidden="true"][data-testid="review-sticky"]`)
	strip.Assert(`.c__rv-chip[data-review-chip="R2"][data-state="ready"]`)
	strip.AssertText(`.c__rv-tid`, "R2")
	strip.AssertText(`.ttl`, "auth: session store")
	strip.AssertText(`.c__rv-pos`, "2 of 5")
	strip.AssertNone(`a`, `button`)
	if n := strip.Count(`.c__rv-segs > span`); n != 5 {
		t.Errorf("mini ribbon = %d segments, want 5", n)
	}
	if got := doc.One(`#rv-header`).Attr("hx-select-oob"); !strings.Contains(got, "#rv-sticky") {
		t.Errorf("header refresh does not swap the strip: %q", got)
	}
	doc.Assert(`#rv-header + [data-rv-header-end]`)

	data.IsUncovered = true
	renderReviewPage(t, data).AssertNone(`#rv-sticky`)
}
