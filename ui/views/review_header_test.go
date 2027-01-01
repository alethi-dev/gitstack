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

// reviewerEntry is a requested reviewer as reviewerEntries builds one.
func reviewerEntry(handle, state, word, detail string) views.ReviewerEntry {
	ulid := "01HP" + strings.ToUpper(handle) + strings.Repeat("0", 22-len(handle))
	return views.ReviewerEntry{
		Key:       ulid,
		Person:    views.ReviewIdentityRow{Handle: handle, ULID: ulid},
		Requested: true, State: state, Word: word, Detail: detail,
	}
}

// TestReviewMetaReviewers: the meta row's Reviewers lists each person in
// their state's ring, with no state words: up to three by avatar and
// handle, more as overlapped avatars, six at most, then +N. Each title
// says the state. The old LGTM item is gone: approvers are in this list.
func TestReviewMetaReviewers(t *testing.T) {
	data := ribbonData()
	doc := renderReviewPage(t, data)
	doc.AssertNone(`[data-testid="review-reviewers"]`, `script[src^="/static/review-reviewers.js"]`, `.c__rv-lgtms`)

	dana := reviewerEntry("dana", "lgtm", "approved", "LGTM on patch 3")
	dana.Person.AvatarURL = "https://avatars.example/dana.png"
	sam := reviewerEntry("sam", "rereview", "outdated", "LGTM on patch 1; patch 3 changed the code")
	rosa := reviewerEntry("rosa", "none", "can't approve", "Can't approve this review")
	rosa.CantApprove = true
	data.ReviewerEntries = []views.ReviewerEntry{dana, sam, rosa}
	doc = renderReviewPage(t, data)
	doc.AssertNone(`.avatar.is-group`)
	rv := doc.One(`[data-testid="review-meta"] [data-testid="review-reviewers"]`)
	names := rv.All(`[data-testid="review-reviewers-names"] .rv-person`)
	if got := attrs(names, "data-state"); !slices.Equal(got, []string{"lgtm", "rereview", "none"}) {
		t.Errorf("states = %q", got)
	}
	if got := attrs(names, "title"); !slices.Equal(got, []string{
		"dana, approved, LGTM on patch 3",
		"sam, outdated, LGTM on patch 1; patch 3 changed the code",
		"rosa, can't approve, Can't approve this review",
	}) {
		t.Errorf("titles = %q", got)
	}
	rv.AssertText(`[data-rv-person="dana"] .handle.rv-cut`, "dana")
	rv.Assert(`[data-rv-person="dana"] .avatar img[src="https://avatars.example/dana.png"]`)
	rv.Assert(`[data-rv-person="rosa"] .handle.is-struck`)
	rv.AssertNone(`.rv-avs`, `.rv-more`, `button`, `[data-rv-reviewers-panel]`)
	doc.AssertNone(`script[src^="/static/review-reviewers.js"]`)

	// A group shows the group glyph in place of an initial.
	sec := views.ReviewerEntry{Key: "policy:security", Group: true, GroupSize: 3, Requested: true,
		Person: views.ReviewIdentityRow{Handle: "security"}, State: "none", Word: "waiting", Detail: "Any 1 of 3 people in security"}
	data.ReviewerEntries = []views.ReviewerEntry{dana, sec}
	rv = renderReviewPage(t, data).One(`[data-testid="review-reviewers"]`)
	rv.Assert(`[data-rv-person="security"] .avatar.is-group svg`)
	rv.AssertNone(`[data-rv-person="security"] img`, `.rv-gh`)
	data.ReviewerEntries = []views.ReviewerEntry{dana, sam, rosa}

	// Eight: six overlapped avatars, each named in its title, then +2.
	for _, h := range []string{"kai", "priya", "ruth", "tom", "ines"} {
		data.ReviewerEntries = append(data.ReviewerEntries, reviewerEntry(h, "none", "waiting", "No LGTM yet"))
	}
	rv = renderReviewPage(t, data).One(`[data-testid="review-reviewers"]`)
	rv.AssertNone(`[data-testid="review-reviewers-names"]`, `.handle`)
	avs := rv.All(`[data-testid="review-reviewers-avatars"] .rv-person[role="img"]`)
	if len(avs) != 6 || avs[0].Attr("aria-label") != "dana, approved, LGTM on patch 3" {
		t.Errorf("avatars = %d, first %q", len(avs), avs[0].Attr("aria-label"))
	}
	more := rv.One(`[data-testid="review-reviewers-more"]`)
	if more.Text() != "+2" || more.Attr("title") != "tom, waiting, No LGTM yet; ines, waiting, No LGTM yet" {
		t.Errorf("more = %q, title %q", more.Text(), more.Attr("title"))
	}
}

// TestReviewReviewersPicker: a viewer who may change the reviewers gets a
// button that opens the picker. The server draws its Requested rows,
// checked, each an option with one state word, the details in its title
// and accessible name, then whoever approved unasked; a requested row the
// viewer may not take off is locked, with the reason on the lock.
func TestReviewReviewersPicker(t *testing.T) {
	data := ribbonData()
	dana := reviewerEntry("dana", "lgtm", "approved", "LGTM on patch 3")
	dana.Person.Name = "Dana Okafor"
	ruth := reviewerEntry("ruth", "lgtm", "approved", "LGTM on patch 2, not requested")
	ruth.Requested = false
	data.ReviewerEntries = []views.ReviewerEntry{dana, reviewerEntry("priya", "none", "queued", "Notified when R2 is ready"), ruth}
	data.ReviewersEdit = &views.ReviewersEdit{
		API:        "/api/v1/repos/joel/gitstack/reviews/R2",
		Candidates: "/api/v1/repos/joel/gitstack/reviewer-candidates",
		ResetAPI:   "/api/v1/repos/joel/gitstack/reviews/R2/reviewer-overrides",
		MeAPI:      "/api/v1/me",
		ScopeAPI:   "/api/v1/me/reviewer-scope",
		AuthorULID: "01HPAUTH000000000000000000",
		ReviewID:   "R2",
		Draft:      true,
		Needs:      []string{"needs an LGTM (security)"},
	}
	doc := renderReviewPage(t, data)
	doc.Assert(`script[src^="/static/review-reviewers.js"]`)
	rv := doc.One(`[data-testid="review-reviewers"]`)
	rv.Assert(`[data-rv-reviewers][data-api="/api/v1/repos/joel/gitstack/reviews/R2"][data-candidates="/api/v1/repos/joel/gitstack/reviewer-candidates"][data-author="01HPAUTH000000000000000000"][data-review-id="R2"][data-draft][data-reset="/api/v1/repos/joel/gitstack/reviews/R2/reviewer-overrides"][data-me="/api/v1/me"][data-scope-api="/api/v1/me/reviewer-scope"]`)
	rv.AssertNone(`[data-rv-reviewers][data-scoped]`, `[data-rv-reviewers-scope]`, `[data-owner-needed]`)
	if got := rv.One(`[data-rv-reviewers]`).Attr("data-needs"); got != `["needs an LGTM (security)"]` {
		t.Errorf("data-needs = %s", got)
	}
	btn := rv.One(`button[data-rv-reviewers-toggle]`)
	if btn.Attr("aria-label") != "Edit reviewers" || btn.Attr("aria-expanded") != "false" || btn.Attr("aria-controls") != "rv-reviewers-panel" {
		t.Errorf("toggle = %s", btn.HTML())
	}
	panel := rv.One(`#rv-reviewers-panel[role="dialog"][data-rv-reviewers-panel][hidden]`)
	panel.Assert(`[data-rv-reviewers-search][hidden] input[role="combobox"][aria-controls="rv-reviewers-list"]`)
	panel.Assert(`#rv-reviewers-list[role="listbox"][aria-multiselectable="true"]`)
	panel.Assert(`[data-rv-reviewers-live][aria-live="polite"]`)
	panel.Assert(`[data-rv-reviewers-foot][hidden] button[data-rv-reviewers-undo]`)
	panel.Assert(`[data-rv-reviewers-group][hidden] button.rv-slot[aria-label="Back"][data-rv-reviewers-back]`)
	secs := panel.All(`.rv-rp-sec`)
	if len(secs) != 2 || secs[0].One(`.n`).Text() != "2" || !strings.HasPrefix(secs[0].Text(), "Requested") || secs[1].Text() != "Also approved" {
		t.Errorf("sections = %d", len(secs))
	}
	opts := panel.All(`[role="option"]`)
	if got := attrs(opts, "aria-selected"); !slices.Equal(got, []string{"true", "true", "false"}) {
		t.Errorf("selected = %q", got)
	}
	if got := attrs(opts, "aria-label"); !slices.Equal(got, []string{
		"dana, Dana Okafor, approved, LGTM on patch 3",
		"priya, queued, Notified when R2 is ready",
		"ruth, approved, LGTM on patch 2, not requested",
	}) {
		t.Errorf("labels = %q", got)
	}
	d := opts[0]
	if d.Attr("title") != "LGTM on patch 3" || d.Attr("id") != "rv-rp-opt-01HPDANA000000000000000000" || d.Attr("data-rv-key") != "01HPDANA000000000000000000" {
		t.Errorf("dana row = %s", d.HTML())
	}
	d.AssertText(`.rv-name`, "Dana Okafor")
	d.AssertText(`.state [data-rv-word-text]`, "approved")
	d.Assert(`input.gs-check[type="checkbox"][checked][tabindex="-1"]`)
	panel.AssertNone(`input[disabled]`, `.rv-lock`, `[aria-disabled]`, `.rv-tag`, `.rv-gh`)

	// A requested row the viewer may not take off is locked with the
	// reason; GitHub's request carries the pull request mark.
	data.ReviewerEntries[0].Lock = "Only a repo admin can remove a reviewer"
	data.ReviewerEntries[1].Lock = "Requested on GitHub; remove it there"
	data.ReviewerEntries[1].GitHub = true
	panel = renderReviewPage(t, data).One(`#rv-reviewers-panel`)
	if n := panel.Count(`[role="option"][aria-disabled="true"] input[checked][disabled]`); n != 2 {
		t.Errorf("locked reviewers = %d, want 2", n)
	}
	panel.AssertText(`#rv-rp-opt-01HPDANA000000000000000000 .rv-lock .sr-only`, "Only a repo admin can remove a reviewer")
	panel.Assert(`#rv-rp-opt-01HPPRIYA00000000000000000[data-rv-github] .rv-gh svg`)
	panel.Assert(`[role="option"][aria-selected="false"]:not([aria-disabled]) input:not([disabled])`)

	// With more than one open review: the scope setting, this review's
	// own changes tagged, and who the stack's list names that this review
	// leaves out, unchecked under Requested.
	data.ReviewerEntries[0].Lock, data.ReviewerEntries[1].Lock = "", ""
	data.ReviewerEntries[1].GitHub = false
	data.ReviewerEntries[1].Tag = "only here"
	data.ReviewersEdit.Scoped = true
	data.ReviewersEdit.NotHere = []views.ReviewerEntry{{Key: "policy:security", Group: true, GroupSize: 3, State: "none", Tag: "not here",
		Person: views.ReviewIdentityRow{Handle: "security"}, Detail: "On the stack's list, left off R2"}}
	panel = renderReviewPage(t, data).One(`#rv-reviewers-panel`)
	panel.Assert(`[data-rv-reviewers-scope] [role="radiogroup"][aria-label="Apply to"] label.iss-seg input[value="stack"][checked]`)
	panel.Assert(`[data-rv-reviewers-scope] input[value="review"]:not([checked])`)
	panel.Assert(`[data-rv-reviewers-changes][hidden] button[data-rv-reviewers-reset]`)
	panel.AssertText(`#rv-rp-opt-01HPPRIYA00000000000000000 .rv-tag`, "only here")
	sec := panel.One(`#rv-rp-opt-policy-security`)
	if sec.Attr("aria-selected") != "false" || sec.Attr("data-rv-key") != "policy:security" || sec.Attr("data-rv-tag") != "not here" {
		t.Errorf("not-here row = %s", sec.HTML())
	}
	sec.Assert(`.avatar.is-group svg`)
	sec.AssertText(`.rv-name`, "3 people")
	sec.AssertText(`.rv-tag`, "not here")
	if got := panel.One(`.rv-rp-sec .n`).Text(); got != "2" {
		t.Errorf("requested count = %s, want 2 (not here is not requested)", got)
	}

	// No one requested yet: the row still offers the picker.
	data.ReviewerEntries = nil
	data.ReviewersEdit.NotHere = nil
	rv = renderReviewPage(t, data).One(`[data-testid="review-reviewers"]`)
	rv.AssertText(`.who`, "No one")
	rv.Assert(`button[data-rv-reviewers-toggle]`)
	rv.AssertNone(`.rv-rp-sec`)
}

// A patchset whose diff a history rewrite changed says so: the approvals on
// the page were given to another diff.
func TestReviewRewrittenNotice(t *testing.T) {
	t.Parallel()
	data := views.ReviewPageData{Repo: "acme/web", ReviewID: "R1", PatchsetNum: 1, LatestPatchsetNum: 1}
	renderReviewPage(t, data).AssertNone(`[data-testid="review-rewritten-notice"]`)
	data.Rewritten = &views.ReviewRewritten{By: "casey", When: "Dec 29 11:56", At: "2026-12-29T11:56:00Z"}
	got := renderReviewPage(t, data).One(`[data-testid="review-notices"] [data-testid="review-rewritten-notice"]`).Text()
	if !strings.Contains(got, "This is not the diff that was reviewed") || !strings.Contains(got, "casey") || !strings.Contains(got, "Dec 29 11:56") {
		t.Errorf("notice = %q", got)
	}
}
