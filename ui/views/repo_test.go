package views_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestRepoHomeStackRowNamesTopReview pins that a stack row names and opens
// its top review, while the stack description's opening paragraph moves to
// the row's hover card (the summary is now off the row itself).
func TestRepoHomeStackRowNamesTopReview(t *testing.T) {
	data := views.RepoHomeData{
		Namespace:     "dev",
		Name:          "sandbox",
		PrimaryBranch: "feature",
		BranchGroups: []views.RepoHomeBranchGroup{
			{
				BranchName:      "feature",
				BranchURL:       "/dev/sandbox?branch=feature",
				Selected:        true,
				Active:          true,
				OpenReviewCount: 2,
				Description:     "Auth end to end.\nStill the first paragraph.\n\nSecond paragraph stays out of the card.",
				Reviews: []views.RepoHomeReview{
					{ReviewID: "R1", Title: "bottom", BranchName: "feature", URL: "/dev/sandbox/reviews/R1", Status: "open", LatestPatchset: 1},
					{ReviewID: "R2", Title: "top", BranchName: "feature", URL: "/dev/sandbox/reviews/R2", Status: "open", LatestPatchset: 1},
				},
			},
		},
	}
	page, cards := parseRepoHomeWithCards(t, data)
	top := page.One(`[data-testid="repo-stack-row"][data-branch="feature"] a[href="/dev/sandbox/reviews/R2"]`)
	top.AssertText(`[data-testid="repo-stack-status"]`, "No CI yet · needs LGTM: R2")
	top.AssertText(`[data-stack-title]`, "top")
	card := cards.One(`[data-stack-card="feature"]`)
	card.AssertText(`[data-stack-card-summary]`, "Auth end to end. Still the first paragraph.")
	if strings.Contains(page.Text()+cards.Text(), "Second paragraph stays out of the card.") {
		t.Errorf("second description paragraph leaked into the stack card")
	}
}

// TestStackCardBranchLine pins that the card's first line holds only the
// status and the last push, and the branch gets a line of its own below
// them, carrying its full name as a tooltip, so a long status label can't
// squeeze a long branch down to a few characters.
func TestStackCardBranchLine(t *testing.T) {
	const branch = "joel/stack-card-landed-pr-and-a-very-long-branch-name"
	data := views.RepoHomeData{
		Namespace: "dev", Name: "sandbox",
		BranchGroups: []views.RepoHomeBranchGroup{{
			BranchName: branch, Active: true, OpenReviewCount: 1, LastActivity: "2h",
			Reviews: []views.RepoHomeReview{{ReviewID: "R1", Title: "top", URL: "/dev/sandbox/reviews/R1", Status: "open", CheckState: "success"}},
		}},
	}
	_, cards := parseRepoHomeWithCards(t, data)
	card := cards.One(`[data-stack-card="` + branch + `"]`)
	head := card.One(`[data-stack-card-head]`)
	head.AssertText(`[data-stack-card-status]`, "CI passed · needs LGTM")
	head.AssertText(`[data-stack-card-pushed]`, "pushed 2h ago")
	if strings.Contains(head.Text(), branch) {
		t.Errorf("status line %q still holds the branch", head.Text())
	}
	line := card.One(`[data-stack-card-branch]`)
	if line.Attr("title") != branch || line.Text() != branch {
		t.Errorf("branch line = text %q title %q; want %q for both", line.Text(), line.Attr("title"), branch)
	}
}

// TestRepoHomeStackChipMarksPRStacks pins the pull-request mark after the
// review id in the chip of a stack synced from a GitHub PR, and its absence
// on a native stack.
func TestRepoHomeStackChipMarksPRStacks(t *testing.T) {
	group := func(branch, id, pr string) views.RepoHomeBranchGroup {
		return views.RepoHomeBranchGroup{
			BranchName: branch, BranchURL: "/dev/sandbox?branch=" + branch, Active: true, OpenReviewCount: 1,
			Reviews: []views.RepoHomeReview{
				{ReviewID: id, Title: branch, BranchName: branch, URL: "/dev/sandbox/reviews/" + id, Status: "open", LatestPatchset: 1, PRNumber: pr},
			},
		}
	}
	page, _ := parseRepoHomeWithCards(t, views.RepoHomeData{
		Namespace: "dev", Name: "sandbox", PrimaryBranch: "main",
		BranchGroups: []views.RepoHomeBranchGroup{group("from-pr", "R1", "12"), group("native", "R2", "")},
	})
	chip := page.One(`[data-testid="repo-stack-row"][data-branch="from-pr"] [data-testid="repo-stack-status"]`)
	chip.Assert(`[data-testid="stack-chip-pr"][title="Synced from PR #12"] svg`)
	if !strings.Contains(chip.Text(), "synced from PR #12") {
		t.Errorf("PR chip text = %q; want the PR named for screen readers", chip.Text())
	}
	page.One(`[data-testid="repo-stack-row"][data-branch="native"]`).AssertNone(`[data-testid="stack-chip-pr"]`)
}

// TestStackCardPRLine pins the card's "From GitHub PR #N" line under the
// branch for a stack synced from a pull request: a link to the PR that
// leaves GitStack in a new tab when its URL is known, plain text when it
// isn't, and no line at all on a native stack.
func TestStackCardPRLine(t *testing.T) {
	group := func(branch string, reviews ...views.RepoHomeReview) views.RepoHomeBranchGroup {
		return views.RepoHomeBranchGroup{BranchName: branch, Active: true, OpenReviewCount: len(reviews), Reviews: reviews}
	}
	review := func(id, pr, prURL string) views.RepoHomeReview {
		return views.RepoHomeReview{ReviewID: id, Title: id, URL: "/dev/sandbox/reviews/" + id, Status: "open", PRNumber: pr, PRURL: prURL}
	}
	_, cards := parseRepoHomeWithCards(t, views.RepoHomeData{
		Namespace: "dev", Name: "sandbox",
		BranchGroups: []views.RepoHomeBranchGroup{
			// The topmost synced review names the PR.
			group("from-pr", review("R1", "11", "https://github.com/acme/web/pull/11"), review("R2", "12", "https://github.com/acme/web/pull/12")),
			group("no-url", review("R3", "13", "")),
			group("native", review("R4", "", "")),
		},
	})
	link := cards.One(`[data-stack-card="from-pr"] [data-stack-card-pr] a`)
	if link.Attr("href") != "https://github.com/acme/web/pull/12" || link.Attr("target") != "_blank" || link.Attr("rel") != "noopener noreferrer" {
		t.Errorf("PR link = href %q target %q rel %q", link.Attr("href"), link.Attr("target"), link.Attr("rel"))
	}
	if got := link.Text(); got != "From GitHub PR #12" {
		t.Errorf("PR link text = %q; want From GitHub PR #12", got)
	}
	link.Assert(`svg`)
	plain := cards.One(`[data-stack-card="no-url"] [data-stack-card-pr]`)
	plain.AssertNone(`a`)
	if got := plain.Text(); got != "From GitHub PR #13" {
		t.Errorf("PR line without a URL = %q; want From GitHub PR #13", got)
	}
	cards.One(`[data-stack-card="native"]`).AssertNone(`[data-stack-card-pr]`)
}

func TestRepoHomeRendersUncoveredCommits(t *testing.T) {
	data := views.RepoHomeData{
		Namespace:       "dev",
		Name:            "sandbox",
		CSRF:            "tok",
		Visibility:      "public",
		ReadmeBranch:    "feature",
		PrimaryBranch:   "feature",
		TreeURL:         "/dev/sandbox/tree/feature/",
		CanCreateReview: true,
		Branches: []views.RepoHomeBranch{
			{Name: "feature", URL: "/dev/sandbox?branch=feature", IsSelected: true, OpenReviewCount: 2, UncoveredCommitCount: 1},
		},
		OpenReviewCount: 2,
		BranchGroups: []views.RepoHomeBranchGroup{
			{
				BranchName:      "feature",
				BranchURL:       "/dev/sandbox?branch=feature",
				Selected:        true,
				IsDefault:       true,
				Active:          true,
				OpenReviewCount: 2,
				Uncovered: views.UncoveredCommitSegment{
					BranchName:    "feature",
					CommitCount:   1,
					ShortSHA:      "abc1234",
					LatestSubject: "uncovered sandbox tip",
				},
				Reviews: []views.RepoHomeReview{
					{ReviewID: "R1", Title: "bottom", BranchName: "feature", URL: "/dev/sandbox/reviews/R1", Status: "open", LatestPatchset: 1},
					{ReviewID: "R2", Title: "top", BranchName: "feature", URL: "/dev/sandbox/reviews/R2", Status: "open", LatestPatchset: 1},
				},
			},
		},
		Uncovered: views.UncoveredCommitSegment{
			BranchName:    "feature",
			CommitCount:   1,
			ShortSHA:      "abc1234",
			LatestSubject: "uncovered sandbox tip",
		},
	}
	doc := parseRepoHome(t, data)
	row := doc.One(`[data-testid="repo-stack-row"][data-branch="feature"]`)
	// The detail rides in the hover title.
	row.AssertText(`a[data-testid="repo-uncovered-commits"][href="/dev/sandbox/branches/feature/uncovered"][title="latest: uncovered sandbox tip / abc1234"]`,
		"1 commit not in a review")
	// The review button opens a create form.
	create := row.One(`details[data-testid="repo-uncovered-create"]`)
	create.AssertText(`summary`, "review")
	form := create.One(`form[hx-post="/dev/sandbox/branches/feature/uncovered/reviews"]`)
	form.Assert(
		`input[name="title"][value="uncovered sandbox tip"][required]`, // title prefilled, editable
		`textarea[name="description"]`,                                 // the stack has no description yet
	)
	form.AssertText(`p`, "1 commit on feature, latest: uncovered sandbox tip")
	form.AssertText(`button[type="submit"]`, "Create review")
	// The stack card stays shut while the create form is open. Only CSS can
	// do that (a group-has variant keyed on the form's data-uncovered-create
	// hook), so this one class token is the interaction contract, not
	// styling.
	slot := row.One(`[data-testid="repo-stack-card"]`)
	if !slices.Contains(strings.Fields(slot.Attr("class")), "group-has-[[data-uncovered-create][open]]/stack:hidden") {
		t.Errorf("stack card slot no longer closes while the create form is open: class=%q", slot.Attr("class"))
	}
	// The Open stacks header leaves uncovered commits to their stack row.
	if header := doc.One(`[data-testid="repo-stacks"] > div:has(h2)`).Text(); strings.Contains(header, "uncovered") {
		t.Errorf("Open stacks header mentions uncovered commits: %q", header)
	}
	doc.AssertNone(`a[href="/dev/sandbox/reviews/UNCOVERED"]`)

	// A stack that already has a description is not offered a second one.
	data.BranchGroups[0].Description = "Auth end to end."
	parseRepoHome(t, data).AssertNone(`[name="description"]`)
}

// TestRepoHomeStacksPanel pins the stack-first panel: active branches render
// as one-line stack rows naming and opening their top review, whose id chip
// carries the stack status on two channels: the top's CI and whether every
// review has an LGTM, with "Approved" the one solid state. Each row's
// hover card lists every review top-down with CI and LGTM summaries. The
// current branch heads the ref bar as a switcher listing every branch.
func TestRepoHomeStacksPanel(t *testing.T) {
	review := func(id string, lgtm bool, check string) views.RepoHomeReview {
		r := views.RepoHomeReview{ReviewID: id, Title: "title " + id, URL: "/dev/sandbox/reviews/" + id, Status: "open", HasLGTM: lgtm, CheckState: check}
		if lgtm {
			r.LGTMs = 1
		}
		return r
	}
	stack := func(branch string, reviews ...views.RepoHomeReview) views.RepoHomeBranchGroup {
		return views.RepoHomeBranchGroup{
			BranchName: branch, BranchURL: "/dev/sandbox?branch=" + strings.ReplaceAll(branch, "/", "%2F"),
			Active: true, OpenReviewCount: len(reviews), Reviews: reviews,
		}
	}
	api := stack("feat/api", review("R1", true, ""), review("R2", true, ""))
	api.LastActivity = "2h"
	run := stack("feat/run", review("R30", true, ""), review("R31", true, "pending"))
	run.LastActivity = "just now"
	data := views.RepoHomeData{
		Namespace:       "dev",
		Name:            "sandbox",
		ReadmeBranch:    "main",
		PrimaryBranch:   "main",
		OpenReviewCount: 13,
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
			api,
			// Failing CI and the missing LGTM below it both show.
			stack("feat/fail", review("R10", true, ""), review("R11", false, ""), review("R12", true, "failure")),
			// Running CI shows beside the missing LGTMs.
			stack("feat/wait", review("R20", false, ""), review("R21", false, "pending")),
			run,
			stack("feat/ok", review("R40", true, "success")),
			// An approved top with CI passing is not ready while a lower review waits.
			stack("feat/lower", review("R50", false, ""), review("R51", true, "success")),
			{BranchName: "old", BranchURL: "/dev/sandbox?branch=old"},
		},
	}
	page, cards := parseRepoHomeWithCards(t, data)
	panel := page.One(`[data-testid="repo-stacks"]`)
	panel.AssertText(`h2`, "Open stacks")
	panel.AssertText(`[data-stack-count]`, "6") // six active stacks
	if header := page.One(`[data-testid="repo-stacks"] > div:has(h2)`).Text(); !strings.Contains(header, "13 reviews open") {
		t.Errorf("panel header = %q; want the open review count", header)
	}

	// Each row opens and names its top review; its chip carries the status.
	for _, tc := range []struct {
		branch, top, ci, lgtm, label string
	}{
		{"feat/api", "R2", "none", "all", "No CI yet · all LGTM"}, // all approved, no CI reported
		{"feat/fail", "R12", "failing", "needed", "CI failing · needs LGTM"},
		{"feat/wait", "R21", "running", "needed", "CI running · needs LGTM"},
		{"feat/run", "R31", "running", "all", "CI running · all LGTM"},
		{"feat/ok", "R40", "passed", "all", "Approved"},
		{"feat/lower", "R51", "passed", "needed", "CI passed · needs LGTM"}, // a lower review still waits
	} {
		row := panel.One(fmt.Sprintf(`[data-testid="repo-stack-row"][data-branch=%q]`, tc.branch))
		link := row.One(`a[href="/dev/sandbox/reviews/` + tc.top + `"]`)
		link.AssertText(`[data-stack-title]`, "title "+tc.top)
		chip := link.One(`[data-testid="repo-stack-status"]`)
		if chip.Attr("data-ci") != tc.ci || chip.Attr("data-lgtm") != tc.lgtm || chip.Attr("title") != tc.label {
			t.Errorf("%s chip = ci %q lgtm %q title %q; want %q %q %q", tc.branch,
				chip.Attr("data-ci"), chip.Attr("data-lgtm"), chip.Attr("title"), tc.ci, tc.lgtm, tc.label)
		}
		// The status is spoken before the id, not only drawn.
		if got, want := chip.Text(), tc.label+": "+tc.top; got != want {
			t.Errorf("%s chip text = %q; want %q", tc.branch, got, want)
		}
	}
	if got := panel.Count(`[data-testid="repo-stack-status"]`); got != 6 {
		t.Errorf("status chip count = %d; want 6 (one per stack)", got)
	}
	if got := page.Count(`[data-tour="demo-reviews"]`); got != 1 {
		t.Errorf("demo-reviews tour target count = %d; want 1", got)
	}
	panel.Assert(`[data-branch="feat/api"] a[href="/dev/sandbox?branch=feat%2Fapi"][title="show files and README on feat/api"]`)

	// Hover cards: status in words, last push, reviews top-down, summaries.
	for branch, want := range map[string][3]string{
		"feat/api":   {"pushed 2h ago", "No CI reported yet.", "Every review is approved."},
		"feat/run":   {"pushed just now", "CI running on R31.", "Every review is approved."},
		"feat/fail":  {"", "CI failing on R12. It tests the whole stack.", "Needs an LGTM: R11."},
		"feat/wait":  {"", "CI running on R21.", "Needs an LGTM: R20, R21."},
		"feat/lower": {"", "CI passed on R51.", "Needs an LGTM: R50."},
	} {
		card := cards.One(`[data-stack-card="` + branch + `"]`)
		if want[0] != "" {
			card.AssertText(`[data-stack-card-pushed]`, want[0])
		}
		card.AssertText(`[data-stack-card-ci]`, want[1])
		card.AssertText(`[data-stack-card-lgtm]`, want[2])
	}
	// The card lists feat/fail's reviews top-down.
	if got := attrs(cards.All(`[data-stack-card="feat/fail"] [data-stack-card-review]`), "data-stack-card-review"); !slices.Equal(got, []string{"R12", "R11", "R10"}) {
		t.Errorf("feat/fail card lists %v; want top-down R12 R11 R10", got)
	}

	// The current branch names the ref bar's switcher, which lists every
	// other branch, idle ones included, and not itself.
	current := page.One(`details[data-testid="repo-current-branch"]`)
	if got := current.One(`summary`).Text(); !strings.HasPrefix(got, "main") {
		t.Errorf("switcher summary = %q; want the current branch", got)
	}
	menu := current.One(`[data-branch-menu-rows]`)
	menu.Assert(`a[href="/dev/sandbox?branch=old"]`)
	menu.AssertText(`a[href="/dev/sandbox?branch=feat%2Fapi"]`, "feat/api 2 open")
	menu.AssertNone(`a[href="/dev/sandbox?branch=main"]`)
	page.AssertNone(`a[href="/dev/sandbox/branches/main"]`)
}

// TestRepoHomeBackToDefaultBranch pins the way back from a stack's branch:
// the selected stack's eye button returns to the default branch instead of
// reloading the same branch. From the default branch it opens the stack's.
func TestRepoHomeBackToDefaultBranch(t *testing.T) {
	groups := func(onStack bool) []views.RepoHomeBranchGroup {
		return []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: !onStack, IsDefault: true},
			{
				BranchName: "feat/api", BranchURL: "/dev/sandbox?branch=feat%2Fapi", Selected: onStack, Active: true, OpenReviewCount: 1,
				Reviews: []views.RepoHomeReview{{ReviewID: "R1", Title: "api", URL: "/dev/sandbox/reviews/R1", Status: "open"}},
			},
		}
	}
	data := views.RepoHomeData{Namespace: "dev", Name: "sandbox", ReadmeBranch: "feat/api", PrimaryBranch: "main", BranchGroups: groups(true)}
	row := `[data-testid="repo-stack-row"][data-branch="feat/api"] `
	parseRepoHome(t, data).Assert(row + `a[href="/dev/sandbox?branch=main"][title="back to main"][aria-label="back to main"]`)

	data.ReadmeBranch, data.BranchGroups = "main", groups(false)
	doc := parseRepoHome(t, data)
	doc.AssertNone(`[title="back to main"]`)
	doc.Assert(row + `a[href="/dev/sandbox?branch=feat%2Fapi"][title="show files and README on feat/api"]`)
}

// TestRepoHomeIssuesPanelCollapsesWhenEmpty proves the GitHub Issues panel
// renders collapsed (no `open` attribute) when there are no open issues, and
// expanded when there are.
func TestRepoHomeIssuesPanelCollapsesWhenEmpty(t *testing.T) {
	base := views.RepoHomeData{
		Namespace:     "dev",
		Name:          "sandbox",
		ReadmeBranch:  "main",
		PrimaryBranch: "main",
		Branches:      []views.RepoHomeBranch{{Name: "main", IsSelected: true}},
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox/branches/main", Selected: true, IsDefault: true},
		},
		HasIssues: true,
	}
	empty := base
	empty.OpenIssueCount = 0
	parseRepoHome(t, empty).Assert(`details[data-testid="repo-issues"]:not([open])`)

	withIssues := base
	withIssues.OpenIssueCount = 2
	withIssues.RecentIssues = []views.RepoHomeIssue{
		{Ref: "#7", Title: "a bug", State: "open", URL: "/dev/sandbox/issues/7"},
	}
	issues := parseRepoHome(t, withIssues).One(`details[data-testid="repo-issues"][open]`)
	assertTextHas(t, issues.One(`a[href="/dev/sandbox/issues/7"]`), "a bug", "#7", "open")
	issues.AssertText(`a[href="/dev/sandbox/issues"]`, "View all issues")
}

// TestRepoHomeRecentlyLandedCard proves the "Recently landed" card renders
// landed reviews (open by default) with who landed them, falls back to a
// bare "landed" for a legacy review, and is absent when nothing landed.
func TestRepoHomeRecentlyLandedCard(t *testing.T) {
	base := views.RepoHomeData{
		Namespace:     "dev",
		Name:          "sandbox",
		ReadmeBranch:  "main",
		PrimaryBranch: "main",
		HistoryURL:    "/dev/sandbox/history",
		Branches:      []views.RepoHomeBranch{{Name: "main", IsSelected: true}},
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
		},
	}
	parseRepoHome(t, base).AssertNone(`[data-testid="repo-landed"]`)

	withLanded := base
	withLanded.LandedToday = 2
	withLanded.RecentlyLanded = []views.RepoHomeLanding{
		{ReviewID: "R7", Title: "db pool split", URL: "/dev/sandbox/reviews/R7", LandedBy: views.HistoryPerson{Handle: "kai"}, When: "4h ago", At: "2026-09-26T08:00:00Z"},
		{ReviewID: "R6", Title: "old land", URL: "/dev/sandbox/reviews/R6", When: "3d ago", At: "2026-09-23T08:00:00Z"},
	}
	// Open by default.
	card := parseRepoHome(t, withLanded).One(`details[data-testid="repo-landed"][open]`)
	summary := card.One(`summary`)
	summary.AssertText(`h2`, "Recently landed")
	assertTextHas(t, summary, "2 today")
	row := card.One(`a[data-testid="repo-landed-row"][href="/dev/sandbox/reviews/R7"]`)
	assertTextHas(t, row, "R7", "db pool split", "landed by")
	if got := row.One(`[data-history-person]`).Text(); !strings.HasSuffix(got, "kai") {
		t.Errorf("lander = %q; want kai", got)
	}
	row.AssertText(`time[datetime="2026-09-26T08:00:00Z"]`, "4h ago")
	card.AssertText(`a[data-testid="repo-landed-link"][href="/dev/sandbox/history"]`, "View history")
	// The legacy row (no lander recorded) reads "landed · 3d ago".
	legacy := card.One(`a[data-testid="repo-landed-row"][href="/dev/sandbox/reviews/R6"]`)
	if text := legacy.Text(); !strings.HasSuffix(text, "landed · 3d ago") || strings.Contains(text, "landed by") {
		t.Errorf("legacy row = %q; want it to read \"landed · 3d ago\"", text)
	}
}

// TestRepoHomeIssuesHeaderShowsOpenCount pins that the Issues card header
// shows the open count, zero included.
func TestRepoHomeIssuesHeaderShowsOpenCount(t *testing.T) {
	data := views.RepoHomeData{
		Namespace:     "dev",
		Name:          "sandbox",
		PrimaryBranch: "main",
		Branches:      []views.RepoHomeBranch{{Name: "main", IsSelected: true}},
		HasIssues:     true,
	}
	summary := parseRepoHome(t, data).One(`[data-testid="repo-issues"] > summary`)
	summary.AssertText(`h2`, "Issues")
	summary.AssertText(`[data-issue-count]`, "0 open")
}

// TestRepoHomeReadOnlyBanner proves the read-only banner renders when
// ReadOnlyBanner is set and is entirely absent otherwise.
func TestRepoHomeReadOnlyBanner(t *testing.T) {
	base := views.RepoHomeData{
		Namespace:     "acme",
		Name:          "site",
		ReadmeBranch:  "main",
		PrimaryBranch: "main",
		Branches:      []views.RepoHomeBranch{{Name: "main", IsSelected: true}},
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/acme/site?branch=main", Selected: true, IsDefault: true},
		},
	}
	if got := renderRepoHome(t, base); strings.Contains(got, `data-testid="readonly-banner"`) {
		t.Errorf("banner should be absent when ReadOnlyBanner is nil\n--- HTML ---\n%s", got)
	}

	withBanner := base
	withBanner.ReadOnlyBanner = &views.ReadOnlyBannerData{
		Namespace:     "acme",
		ExportCommand: "git clone --mirror https://gitstack.example.com/acme/site.git",
		LimitClause:   "over its plan member limit",
		LimitDetail:   "Members: 5 of 3 (2 over)",
	}
	got := renderRepoHome(t, withBanner)
	for _, s := range []string{
		`data-testid="readonly-banner"`,
		"This namespace is over its plan member limit, so repos are read only.",
		"Members: 5 of 3 (2 over)",
		`href="mailto:dev@alethi.dev"`,
		"acme/site.git",
	} {
		if !strings.Contains(got, s) {
			t.Errorf("read-only banner missing %q\n--- HTML ---\n%s", s, got)
		}
	}
}

// TestRepoHomeGraceBanner proves the grace banner renders when GraceBanner is
// set, and that it never renders alongside the read-only banner (read-only
// wins) even if a caller mistakenly sets both.
func TestRepoHomeGraceBanner(t *testing.T) {
	base := views.RepoHomeData{
		Namespace:     "acme",
		Name:          "site",
		ReadmeBranch:  "main",
		PrimaryBranch: "main",
		Branches:      []views.RepoHomeBranch{{Name: "main", IsSelected: true}},
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/acme/site?branch=main", Selected: true, IsDefault: true},
		},
	}

	withGrace := base
	withGrace.GraceBanner = &views.GraceBannerData{GraceEnds: "July 31, 2026", PaymentURL: "/acme/-/settings"}
	got := renderRepoHome(t, withGrace)
	for _, s := range []string{
		`data-testid="grace-banner"`,
		"We could not charge your payment method. Your Pro plan stays active until July 31, 2026.",
		`href="/acme/-/settings"`,
	} {
		if !strings.Contains(got, s) {
			t.Errorf("grace banner missing %q\n--- HTML ---\n%s", s, got)
		}
	}

	both := base
	both.ReadOnlyBanner = &views.ReadOnlyBannerData{Namespace: "acme", ExportCommand: "git clone --mirror x", LimitClause: "over its plan limits"}
	both.GraceBanner = &views.GraceBannerData{GraceEnds: "July 31, 2026", PaymentURL: "/acme/-/settings"}
	gotBoth := renderRepoHome(t, both)
	if !strings.Contains(gotBoth, `data-testid="readonly-banner"`) {
		t.Errorf("read-only banner should render when both are set\n--- HTML ---\n%s", gotBoth)
	}
	if strings.Contains(gotBoth, `data-testid="grace-banner"`) {
		t.Errorf("grace banner should never render alongside read-only\n--- HTML ---\n%s", gotBoth)
	}
}

func renderRepoHome(t *testing.T, data views.RepoHomeData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := views.RepoHome(data).Render(laneCtx(t), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func parseRepoHome(t *testing.T, data views.RepoHomeData) htmltest.Node {
	t.Helper()
	return htmltest.Parse(t, renderRepoHome(t, data))
}

// TestRepoHomeStackChipNoLGTMNeeded pins the chip and card for a stack
// that meets a policy needing no LGTM (no policy file) without anyone's
// LGTM: the chip keeps the approved fill, since nothing blocks the land on
// approvals, but its words and the card never claim an LGTM nobody gave,
// nor call the stack Approved once its CI passes.
func TestRepoHomeStackChipNoLGTMNeeded(t *testing.T) {
	review := func(id string, lgtms int) views.RepoHomeReview {
		return views.RepoHomeReview{ReviewID: id, Title: "title " + id, URL: "/dev/sandbox/reviews/" + id, Status: "open", HasLGTM: true, LGTMs: lgtms}
	}
	// passed is a review whose CI passed: the stack is ready to land.
	passed := func(id string, lgtms int) views.RepoHomeReview {
		r := review(id, lgtms)
		r.CheckState = "success"
		return r
	}
	group := func(branch string, reviews ...views.RepoHomeReview) views.RepoHomeBranchGroup {
		return views.RepoHomeBranchGroup{BranchName: branch, BranchURL: "/dev/sandbox?branch=" + branch, Active: true, OpenReviewCount: len(reviews), Reviews: reviews}
	}
	data := views.RepoHomeData{
		Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main", OpenReviewCount: 6,
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
			group("none", review("R1", 0), review("R2", 0)),
			group("mixed", review("R3", 1), review("R4", 0)),
			group("passed", passed("R5", 0)),
			group("passed-lgtm", passed("R6", 1)),
		},
	}
	page, cards := parseRepoHomeWithCards(t, data)
	for _, tc := range []struct{ branch, lgtm, label, line string }{
		{"none", "not-needed", "No CI yet · no LGTM needed", "No LGTM needed to land."},
		{"mixed", "not-needed", "No CI yet · no LGTM needed", "No LGTM needed to land."},
		// Ready to land with no one's LGTM: still not "Approved".
		{"passed", "not-needed", "CI passed · no LGTM needed", "No LGTM needed to land."},
	} {
		chip := page.One(`[data-testid="repo-stack-row"][data-branch="` + tc.branch + `"] [data-testid="repo-stack-status"]`)
		if chip.Attr("data-lgtm") != tc.lgtm || chip.Attr("title") != tc.label {
			t.Errorf("%s chip = lgtm %q title %q; want %q %q", tc.branch, chip.Attr("data-lgtm"), chip.Attr("title"), tc.lgtm, tc.label)
		}
		cards.One(`[data-stack-card="`+tc.branch+`"]`).AssertText(`[data-stack-card-lgtm]`, tc.line)
	}
	// Ready with every LGTM given is the one stack called Approved.
	if got := page.One(`[data-testid="repo-stack-row"][data-branch="passed-lgtm"] [data-testid="repo-stack-status"]`).Attr("title"); got != "Approved" {
		t.Errorf("passed-lgtm chip title = %q; want Approved", got)
	}
	// Per review: a check only for the one with an LGTM; the one needing
	// nothing gets an empty slot that keeps the ids aligned, not a mark.
	mixed := cards.One(`[data-stack-card="mixed"]`)
	mixed.AssertText(`[data-stack-card-review="R3"] .sr-only`, "LGTM")
	mixed.AssertNone(`[data-stack-card-review="R4"] svg`)
	if n := mixed.Count(`[data-stack-card-review="R4"] span[aria-hidden="true"]`); n != 1 {
		t.Errorf("mixed R4 has %d alignment slots; want 1", n)
	}
	// No review earns a mark: no mark column at all, rows start with the id.
	cards.One(`[data-stack-card="none"]`).AssertNone(`[data-stack-card-review] svg`, `[data-stack-card-review] span[aria-hidden="true"]`)
}

// parseRepoHomeWithCards parses the repo home and its lazily loaded stack
// cards fragment, for assertions on card content.
func parseRepoHomeWithCards(t *testing.T, data views.RepoHomeData) (page, cards htmltest.Node) {
	t.Helper()
	var buf bytes.Buffer
	if err := views.RepoStackCards(data.Namespace, data.Name, data.BranchGroups).Render(laneCtx(t), &buf); err != nil {
		t.Fatalf("render cards: %v", err)
	}
	return parseRepoHome(t, data), htmltest.Parse(t, buf.String())
}

// TestRepoHomeStackWithoutReviewsOpensUncovered pins that a branch with only
// uncovered commits still gets a direct link: its title opens the uncovered
// diff, since there is no review page to land on yet.
func TestRepoHomeStackWithoutReviewsOpensUncovered(t *testing.T) {
	data := views.RepoHomeData{
		Namespace: "dev",
		Name:      "sandbox",
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
			{
				BranchName: "wip", BranchURL: "/dev/sandbox?branch=wip", Active: true,
				Uncovered: views.UncoveredCommitSegment{BranchName: "wip", CommitCount: 2},
			},
		},
	}
	row := parseRepoHome(t, data).One(`[data-testid="repo-stack-row"][data-branch="wip"]`)
	row.Assert(`a[href="/dev/sandbox/branches/wip/uncovered"]:not([data-testid])`)
	if got := row.One(`a[href="/dev/sandbox/branches/wip/uncovered"]:not([data-testid])`).Text(); got != "wip" {
		t.Errorf("uncovered-only stack title = %q; want the branch name", got)
	}
	// A stack with no reviews has no stack card.
	row.AssertNone(`[data-testid="repo-stack-card"]`)
}

// TestRepoHomeSettingsCard pins the repo home's Settings card: it replaces
// the old "Manage access" card and Danger zone, and shows for a viewer who
// holds either repo settings permission, since the settings page renders
// whichever sections the viewer holds.
func TestRepoHomeSettingsCard(t *testing.T) {
	base := views.RepoHomeData{
		Namespace:     "dev",
		Name:          "sandbox",
		ReadmeBranch:  "main",
		PrimaryBranch: "main",
		Branches:      []views.RepoHomeBranch{{Name: "main", IsSelected: true}},
	}
	for _, tc := range []struct {
		name           string
		manage, delete bool
		want           bool
	}{
		{"neither", false, false, false},
		{"manage only", true, false, true},
		{"delete only", false, true, true},
		{"both", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			d.CanManageAccess, d.CanDelete = tc.manage, tc.delete
			html := renderRepoHome(t, d)
			doc := htmltest.Parse(t, html)
			if got := doc.Has(`a[data-testid="repo-settings-link"][href="/dev/sandbox/settings"]`); got != tc.want {
				t.Errorf("settings button shown = %v; want %v", got, tc.want)
			}
			if tc.want {
				doc.AssertText(`[data-testid="repo-settings-link"] span`, "Settings")
			}
			for _, gone := range []string{"Manage access", "repo-danger-zone", "data-repo-delete"} {
				if strings.Contains(html, gone) {
					t.Errorf("repo home still renders %q", gone)
				}
			}
		})
	}
}

// TestRepoHomeOpenStacksCap pins that the Open stacks panel shows at most
// ten stacks, counts the rest in its footer link to the stacks page, and
// loads cards only for the rows it shows.
func TestRepoHomeOpenStacksCap(t *testing.T) {
	data := views.RepoHomeData{Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main"}
	for i := range 12 {
		b := fmt.Sprintf("s%02d", i)
		data.BranchGroups = append(data.BranchGroups, views.RepoHomeBranchGroup{
			BranchName: b, Active: true, OpenReviewCount: 1,
			Reviews: []views.RepoHomeReview{{ReviewID: fmt.Sprintf("R%d", i+1), Title: b, URL: "/r", Status: "open"}},
		})
	}
	panel := parseRepoHome(t, data).One(`[data-testid="repo-stacks"]`)
	if n := panel.Count(`[data-testid="repo-stack-row"]`); n != 10 {
		t.Errorf("rows = %d; want 10", n)
	}
	panel.AssertText(`[data-stack-count]`, "12") // the header still counts every stack
	panel.AssertText(`a[href="/dev/sandbox/stacks"][data-testid="repo-stacks-all"]`, "View all 12 open stacks")
	panel.Assert(`[data-stack-cards-loader][hx-get="/dev/sandbox/-/stack-cards?b=s00&b=s01&b=s02&b=s03&b=s04&b=s05&b=s06&b=s07&b=s08&b=s09"]`)
	panel.AssertNone(`[data-branch="s10"]`)
}

// TestRepoHomeLazyStackCards pins that the repo home ships an empty card
// slot per stack plus one loader, not the cards: the stack-cards fragment
// fills each slot out of band, keyed by the same id.
func TestRepoHomeLazyStackCards(t *testing.T) {
	data := views.RepoHomeData{
		Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main",
		BranchGroups: []views.RepoHomeBranchGroup{
			{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true},
			{
				BranchName: "feat/a b", BranchURL: "/dev/sandbox?branch=feat%2Fa+b", Active: true, OpenReviewCount: 1,
				Reviews: []views.RepoHomeReview{{ReviewID: "R7", Title: "seven", URL: "/dev/sandbox/reviews/R7", Status: "open"}},
			},
		},
	}
	page, cards := parseRepoHomeWithCards(t, data)
	slot := page.One(`[data-branch="feat/a b"] #stack-card-6465762f73616e64626f783a666561742f612062[data-testid="repo-stack-card"]`)
	if slot.Text() != "" || slot.Has("*") {
		t.Errorf("the page rendered card content; cards load lazily: %s", slot.HTML())
	}
	page.Assert(`[data-stack-cards-loader][hx-get="/dev/sandbox/-/stack-cards?b=feat%2Fa+b"][hx-trigger="mouseenter once from:closest section, focusin once from:closest section"][hx-swap="none"]`)

	cards.One(`#stack-card-6465762f73616e64626f783a666561742f612062[hx-swap-oob="innerHTML"]`).AssertText(`[data-stack-card-lgtm]`, "Needs an LGTM: R7.")
	// main has no reviews, so no card.
	cards.AssertNone(`#stack-card-6465762f73616e64626f783a6d61696e`)
}

// TestStackCardIDKeyedByRepo pins that a card slot id names the repo as well
// as the branch: the dashboard lists stacks from several repos on one page,
// and two repos often carry a branch of the same name.
func TestStackCardIDKeyedByRepo(t *testing.T) {
	ids := map[string]string{}
	for _, k := range [][3]string{
		{"dev", "sandbox", "main"},
		{"dev", "other", "main"},
		{"acme", "sandbox", "main"},
		{"dev", "sandbox", "feat/a"},
		{"dev", "sandbox/feat", "a"},
	} {
		id := views.StackCardID(k[0], k[1], k[2])
		if prev, dup := ids[id]; dup {
			t.Errorf("StackCardID(%q) = %q, same as %s", k, id, prev)
		}
		ids[id] = strings.Join(k[:], " ")
		if !strings.HasPrefix(id, "stack-card-") || strings.ContainsAny(strings.TrimPrefix(id, "stack-card-"), "/: ") {
			t.Errorf("StackCardID(%q) = %q; want stack-card- plus hex", k, id)
		}
	}
}

// TestRepoHomeBranchSwitcherCapped pins the switcher's cap: past
// branchMenuCap other branches the page renders only the first ones and a
// "Show all" row that fetches the full list, whose first new row takes
// focus.
func TestRepoHomeBranchSwitcherCapped(t *testing.T) {
	groups := []views.RepoHomeBranchGroup{{BranchName: "main", BranchURL: "/dev/sandbox?branch=main", Selected: true, IsDefault: true}}
	for i := 0; i < 25; i++ {
		b := fmt.Sprintf("b%02d", i)
		groups = append(groups, views.RepoHomeBranchGroup{BranchName: b, BranchURL: "/dev/sandbox?branch=" + b})
	}
	data := views.RepoHomeData{Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main", BranchGroups: groups}
	menu := parseRepoHome(t, data).One(`[data-testid="repo-current-branch"] [data-branch-menu-rows]`)
	menu.Assert(`a[href="/dev/sandbox?branch=b19"]`)
	menu.AssertNone(`a[href="/dev/sandbox?branch=b20"]`)
	menu.AssertText(`button[data-testid="repo-branch-menu-more"][hx-get="/dev/sandbox/-/repo-branch-menu?branch=main"][hx-target="closest [data-branch-menu-rows]"][hx-swap="innerHTML"]`,
		"Show all 25 branches")

	var buf bytes.Buffer
	if err := views.RepoBranchMenuRows(groups).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render rows: %v", err)
	}
	rows := htmltest.Parse(t, buf.String())
	if got := rows.Count("a"); got != 25 {
		t.Errorf("full list has %d rows; want 25 (every branch but main)", got)
	}
	// The first row past the cap (b20), and only it, takes focus.
	rows.Assert(`a[href="/dev/sandbox?branch=b20"][title="show files and README on b20"][autofocus]`)
	if got := rows.Count("[autofocus]"); got != 1 {
		t.Errorf("autofocus rows = %d; want 1", got)
	}

	// At the cap (main plus 20 others) there is no "Show all" row.
	data.BranchGroups = groups[:21]
	parseRepoHome(t, data).AssertNone(`[data-testid="repo-branch-menu-more"]`)
}

// A protection warning links to the settings page's GitHub section when the
// viewer can open it; other mirror alerts carry no link.
func TestRepoHomeMirrorAlertFixLink(t *testing.T) {
	data := views.RepoHomeData{Namespace: "dev", Name: "sandbox", ReadmeBranch: "main", PrimaryBranch: "main",
		MirrorAlert: &views.RepoMirrorAlert{
			Headline: "GitHub will refuse GitStack's pushes to main", Detail: "Ruleset x requires a pull request before merging.",
			Protected: true, FixURL: "/dev/sandbox/settings#github",
		}}
	alert := parseRepoHome(t, data).One(`[data-testid="mirror-alert"]`)
	assertTextHas(t, alert, "GitHub will refuse GitStack's pushes to main", "Ruleset x requires a pull request before merging.")
	alert.AssertText(`a[href="/dev/sandbox/settings#github"][hx-boost="false"][data-testid="mirror-alert-fix"]`, "See the rules and how to fix it")

	data.MirrorAlert.FixURL = ""
	parseRepoHome(t, data).AssertNone(`[data-testid="mirror-alert-fix"]`)
}

// TestClosedStackCard pins the card of a stack with nothing open left: the
// outcome in the landed (or abandoned) tone with when it happened, the
// branch and PR lines, the description's opening, each review top-down
// marked landed or abandoned in place of an LGTM, and where it landed in
// place of the CI and LGTM lines.
func TestClosedStackCard(t *testing.T) {
	review := func(id, status string) views.RepoHomeReview {
		return views.RepoHomeReview{ReviewID: id, Title: "title " + id, URL: "/dev/sandbox/reviews/" + id, Status: status}
	}
	var buf bytes.Buffer
	groups := []views.RepoHomeBranchGroup{
		{
			BranchName: "feat/done", Active: true, Closed: views.StacksStateLanded, Base: "release/1.x", LastActivity: "3h",
			Description: "Ships the thing.\n\nDetails stay out.",
			Reviews:     []views.RepoHomeReview{review("R1", "landed"), review("R2", "abandoned"), {ReviewID: "R3", Title: "title R3", URL: "/r3", Status: "landed", PRNumber: "9", PRURL: "https://github.com/acme/web/pull/9"}},
		},
		{BranchName: "feat/dropped", Active: true, Closed: views.StacksStateAbandoned, LastActivity: "just now", Reviews: []views.RepoHomeReview{review("R4", "abandoned")}},
	}
	if err := views.RepoStackCards("dev", "sandbox", groups).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	cards := htmltest.Parse(t, buf.String())

	landed := cards.One(`[data-stack-card="feat/done"][data-stack-card-closed="landed"]`)
	landed.AssertText(`[data-stack-card-status]`, "Landed")
	if cls := landed.One(`[data-stack-card-status]`).Attr("class"); !strings.Contains(cls, "text-console-landed") || !strings.Contains(cls, "rounded-[3px]") {
		t.Errorf("landed label class = %q; want the landed tone, square", cls)
	}
	landed.AssertText(`[data-stack-card-closed-at]`, "landed 3h ago")
	landed.AssertText(`[data-stack-card-branch]`, "feat/done")
	landed.AssertText(`[data-stack-card-pr] a[href="https://github.com/acme/web/pull/9"]`, "From GitHub PR #9")
	landed.AssertText(`[data-stack-card-summary]`, "Ships the thing.")
	if got := attrs(landed.All(`[data-stack-card-review]`), "data-stack-card-review"); !slices.Equal(got, []string{"R3", "R2", "R1"}) {
		t.Errorf("landed card lists %v; want top-down R3 R2 R1", got)
	}
	landed.AssertText(`[data-stack-card-review="R3"] .sr-only`, "landed")
	landed.AssertText(`[data-stack-card-review="R2"] .sr-only`, "abandoned")
	landed.AssertText(`[data-stack-card-outcome]`, "Landed into release/1.x.")
	landed.AssertNone(`[data-stack-card-ci]`, `[data-stack-card-lgtm]`, `[data-stack-card-pushed]`)

	dropped := cards.One(`[data-stack-card="feat/dropped"][data-stack-card-closed="abandoned"]`)
	dropped.AssertText(`[data-stack-card-status]`, "Abandoned")
	dropped.AssertText(`[data-stack-card-closed-at]`, "abandoned just now")
	dropped.AssertText(`[data-stack-card-outcome]`, "Abandoned without landing.")
	dropped.AssertNone(`[data-stack-card-pr]`, `[data-stack-card-summary]`)
}
