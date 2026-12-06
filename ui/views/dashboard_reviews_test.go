package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// reviewsList is a Reviews page with one row of each kind: a stack ready to
// land (the primary action), a review request, a branch with commits not in
// a review, a stack waiting on someone else, and a landed stack.
func reviewsList() views.DashboardReviewList {
	return views.DashboardReviewList{
		BaseURL: "/alice", Filter: views.DashboardReviewsOpen, Sort: views.DashboardReviewsSortPriority,
		Page: 1, TotalPages: 1, Total: 5, From: 1, To: 5,
		Rows: []views.DashboardReviewRow{
			{
				Namespace: "alice", Name: "pay", Branch: "add-auth",
				Group: views.RepoHomeBranchGroup{BranchName: "add-auth", Reviews: []views.RepoHomeReview{
					{ReviewID: "R22", Title: "auth: model", HasLGTM: true},
					{ReviewID: "R23", Title: "auth: endpoint", HasLGTM: true},
					{ReviewID: "R24", Title: "auth: login UI", CheckState: "success"},
				}},
				Title: "auth: login UI", TitleURL: "/alice/pay/reviews/R24", Detail: "2 of 3 approved",
				Age: "6d", AgeTitle: "2026-09-29 12:00 UTC",
				Action: "Land R22-R23", ActionURL: "/alice/pay/reviews/R23", ActionTone: views.DashboardActionPrimary, Card: true,
			},
			{
				Namespace: "acme", Name: "web", Tint: 1, Branch: "checkout",
				Group: views.RepoHomeBranchGroup{BranchName: "checkout", Reviews: []views.RepoHomeReview{
					{ReviewID: "R11", Title: "checkout: one page", CheckState: "pending", NeedsViewer: true},
				}},
				Title: "checkout: one page", TitleURL: "/acme/web/reviews/R11", Detail: "from priya · 0 of 1 approved",
				Age: "4d", Action: "Review R11", ActionURL: "/acme/web/reviews/R11", ActionTone: views.DashboardActionSecondary, Card: true,
			},
			{
				Namespace: "alice", Name: "pay", Branch: "wip",
				Group: views.RepoHomeBranchGroup{BranchName: "wip"},
				Title: "wip", TitleURL: "/alice/pay/branches/wip/uncovered", Detail: "2 commits · not in a review",
				Age: "1h", Action: "Create review", ActionURL: "/alice/pay/branches/wip/uncovered", ActionTone: views.DashboardActionSecondary,
			},
			{
				Namespace: "alice", Name: "infra", Branch: "alarms",
				Group: views.RepoHomeBranchGroup{BranchName: "alarms", Reviews: []views.RepoHomeReview{
					{ReviewID: "R8", Title: "alarms: page on 5xx", CheckState: "failure", HasLGTM: true, LGTMs: 1},
				}},
				Title: "alarms: page on 5xx", TitleURL: "/alice/infra/reviews/R8", Detail: "waiting on theo · R8: needs 1 more LGTM (1 of 2)",
				Age: "2d", Action: "Open stack", ActionURL: "/alice/infra/reviews/R8", ActionTone: views.DashboardActionQuiet, Card: true,
			},
			{
				Namespace: "alice", Name: "pay", Branch: "idempotency", Landed: true,
				Group: views.RepoHomeBranchGroup{BranchName: "idempotency", Reviews: []views.RepoHomeReview{
					{ReviewID: "R31", Title: "middleware: idempotency keys", Status: "landed"},
				}},
				Title: "middleware: idempotency keys", TitleURL: "/alice/pay/reviews/R31", Detail: "1 review landed",
				Age: "1d", Action: "Open stack", ActionURL: "/alice/pay/reviews/R31", ActionTone: views.DashboardActionQuiet,
			},
		},
	}
}

func renderReviews(t *testing.T, l views.DashboardReviewList) (string, htmltest.Node) {
	t.Helper()
	var buf bytes.Buffer
	if err := views.DashboardReviews(l).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String(), htmltest.Parse(t, buf.String())
}

func TestDashboardReviewRows(t *testing.T) {
	html, doc := renderReviews(t, reviewsList())
	if strings.Contains(html, "—") || strings.Contains(html, "rounded-full\"") {
		t.Error("reviews render an em-dash or a round chip")
	}
	doc.AssertText(`[data-dashboard-reviews-range]`, "1-5 of 5")

	// Columns: repository, stack, age, then the action; no Why column and
	// no reason chip anywhere.
	var heads []string
	for _, h := range doc.One(`#dashboard-reviews > div[aria-hidden="true"]`).All("span") {
		heads = append(heads, h.Text())
	}
	if got := strings.Join(heads, "|"); got != "Repository|Stack|Age|" {
		t.Errorf("column heads = %q; want Repository|Stack|Age|", got)
	}
	if strings.Contains(html, "data-dashboard-why") || strings.Contains(html, "data-why") || strings.Contains(html, ">Why<") {
		t.Error("reviews still render a why chip")
	}

	// Ready to land: the repo first, the repo page's stack chip for the top
	// review (CI passed, some review still needs an LGTM: hollow and dashed),
	// the title opening the review needing attention, the primary button.
	land := doc.One(`[data-dashboard-review="alice/pay:add-auth"]`)
	order := []string{`data-dashboard-review-repo`, `data-dashboard-review-title`, `data-dashboard-review-age`, `data-dashboard-review-action`, `data-testid="dashboard-stack-card"`}
	rowHTML, last := land.HTML(), -1
	for _, marker := range order {
		i := strings.Index(rowHTML, marker)
		if i <= last {
			t.Errorf("row cells out of order at %s; want repo, stack, age, action, card", marker)
		}
		last = i
	}
	land.One(`a[data-dashboard-review-repo][href="/alice/pay"][title="alice/pay"]`).AssertText(`span.min-w-0`, "pay")
	chip := land.One(`a[data-dashboard-review-title][href="/alice/pay/reviews/R24"] [data-testid="dashboard-stack-status"][data-ci="passed"][data-lgtm="needed"][title="CI passed · needs LGTM"]`)
	if c := chip.Attr("class"); !strings.Contains(c, "border-dashed") || !strings.Contains(c, "text-console-add") {
		t.Errorf("stack chip class = %q; want the repo page's dashed passed chip", c)
	}
	if !strings.Contains(chip.Text(), "R24") {
		t.Errorf("stack chip text = %q", chip.Text())
	}
	// The whole row opens the stack: a pointer cursor and a link under the
	// row's content, kept out of the tab order and the accessibility tree;
	// the row's own links and button sit above it.
	if c := land.Attr("class"); !strings.Contains(c, "cursor-pointer") || !strings.Contains(c, "hover:bg-console-bg-2/55") {
		t.Errorf("row class = %q; want a pointer and a hover background", c)
	}
	land.Assert(`a[data-dashboard-review-row-link][href="/alice/pay/reviews/R24"][tabindex="-1"][aria-hidden="true"].absolute.inset-0`)
	for _, sel := range []string{`a[data-dashboard-review-repo]`, `a[data-dashboard-review-title]`} {
		if c := land.One(sel).Attr("class"); !strings.Contains(c, "relative z-[1]") {
			t.Errorf("%s class = %q; want it above the row link", sel, c)
		}
	}
	land.AssertText(`[data-dashboard-review-age]`, "6d")
	land.AssertText(`a[data-dashboard-review-action="primary"][href="/alice/pay/reviews/R23"].gs-btn-primary`, "Land R22-R23")

	// Review requested: CI running chip, the review button.
	req := doc.One(`[data-dashboard-review="acme/web:checkout"]`)
	req.Assert(`[data-testid="dashboard-stack-status"][data-ci="running"]`)
	req.AssertText(`a[data-dashboard-review-action="secondary"].gs-btn-secondary`, "Review R11")

	// Not in review: no chip, the branch in place of chip and title, the
	// commit count and "not in a review" on line two, Create review.
	wip := doc.One(`[data-dashboard-review="alice/pay:wip"]`)
	wip.AssertNone(`[data-testid="dashboard-stack-status"]`, `[data-testid="dashboard-stack-card"]`)
	wip.AssertText(`a[data-dashboard-review-title][href="/alice/pay/branches/wip/uncovered"]`, "wip")
	// (The trailing age only shows below 1100px.)
	if d := wip.One(`[data-dashboard-review-detail]`).Text(); d != "2 commits · not in a review · 1h" {
		t.Errorf("uncovered line two = %q", d)
	}
	if strings.Contains(wip.HTML(), "console-amber") {
		t.Error("uncovered row kept its amber chip")
	}
	wip.AssertText(`a[data-dashboard-review-action]`, "Create review")

	// Waiting on someone else: who it waits on leads line two after the
	// branch, failing tinted chip (approved), quiet Open stack.
	wait := doc.One(`[data-dashboard-review="alice/infra:alarms"]`)
	if d := wait.One(`[data-dashboard-review-detail]`).Text(); !strings.HasPrefix(d, "alarms") || !strings.Contains(d, "waiting on theo · R8: needs 1 more LGTM (1 of 2)") {
		t.Errorf("waiting line two = %q", d)
	}
	if c := wait.One(`[data-testid="dashboard-stack-status"][data-ci="failing"][data-lgtm="all"]`).Attr("class"); strings.Contains(c, "border-dashed") || !strings.Contains(c, "bg-console-del/12") {
		t.Errorf("approved failing chip class = %q; want tinted", c)
	}
	wait.AssertText(`a[data-dashboard-review-action="quiet"].gs-btn-ghost`, "Open stack")

	// Landed: the landed chip.
	doc.One(`[data-dashboard-review="alice/pay:idempotency"]`).Assert(`[data-testid="dashboard-stack-status"][data-landed]`)

	// Only the solid Ready chip is filled: none of these is ready.
	for _, c := range doc.All(`[data-testid="dashboard-stack-status"][data-ci]`) {
		if strings.Contains(c.Attr("class"), "bg-console-add text-console-bg-0") {
			t.Errorf("a non-ready chip rendered solid: %s", c.HTML())
		}
	}
}

func TestDashboardReviewsEmptyAndPager(t *testing.T) {
	_, doc := renderReviews(t, views.DashboardReviewList{BaseURL: "/alice", Filter: views.DashboardReviewsNeedsYou, Page: 1, TotalPages: 1, EmptyMessage: "Nothing needs you right now."})
	doc.AssertText(`[data-dashboard-reviews-empty]`, "Nothing needs you right now.")
	doc.AssertText(`[data-dashboard-reviews-range]`, "0 of 0")

	l := reviewsList()
	l.Page, l.TotalPages, l.Total, l.From, l.To = 2, 3, 25, 11, 20
	l.PrevURL, l.NextURL = "/alice?filter=open&view=reviews", "/alice?filter=open&page=3&view=reviews"
	l.Pages = []views.DashboardPageLink{{Num: 1, URL: l.PrevURL}, {Num: 2, URL: "/alice?filter=open&page=2&view=reviews", Current: true}, {Num: 3, URL: l.NextURL}}
	_, doc = renderReviews(t, l)
	doc.Assert(
		`nav[aria-label="Review pages"] a[href="/alice?filter=open&page=3&view=reviews"][hx-target="#dashboard-reviews"][hx-push-url="true"]`,
		`nav[aria-label="Review pages"] a[aria-current="page"]`,
	)
}

// TestDashboardViewSwitch pins the table heading: two folder tabs over the
// table card that swap the table section and push the URL, the shown one
// selected and joined to the card, and the Reviews count blue whenever
// stacks need the viewer. The filters are a segmented control inside the
// card. Without a switch (an org home a visitor is not a member of) the
// heading is one plain tab.
func TestDashboardViewSwitch(t *testing.T) {
	render := func(tbl views.DashboardTable) htmltest.Node {
		t.Helper()
		var buf bytes.Buffer
		if err := views.DashboardTableSection(tbl).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return htmltest.Parse(t, buf.String())
	}
	sw := views.DashboardViewSwitch{RepoCount: 3, ReviewCount: 6, ReposURL: "/alice?view=repos", ReviewsURL: "/alice?view=reviews"}
	blue := "bg-console-blue"

	sw.View = views.DashboardViewReviews
	doc := render(views.DashboardTable{View: views.DashboardViewReviews, Switch: sw, Reviews: reviewsList()})
	doc.Assert(`section#dashboard-table[data-dashboard-view="reviews"][aria-label="Reviews"][data-tour="demo-queue"]`)
	doc.Assert(`[role="tablist"][aria-label="Dashboard view"]`)
	reviews := doc.One(`a[role="tab"][data-dashboard-view-tab="Reviews"][aria-selected="true"][href="/alice?view=reviews"][hx-target="#dashboard-table"][hx-push-url="true"]`)
	repos := doc.One(`a[role="tab"][data-dashboard-view-tab="Repositories"][aria-selected="false"][href="/alice?view=repos"][data-tour="demo-repos"]`)
	if c := reviews.All("span")[1]; c.Text() != "6" || !strings.Contains(c.Attr("class"), blue) {
		t.Errorf("active Reviews count = %q class %q; want 6 in blue", c.Text(), c.Attr("class"))
	}
	if c := repos.All("span")[1]; c.Text() != "3" || strings.Contains(c.Attr("class"), blue) {
		t.Errorf("Repositories count = %q class %q; want 3, not blue", c.Text(), c.Attr("class"))
	}
	if c := reviews.Attr("class"); !strings.Contains(c, "-mb-px") || !strings.Contains(c, "bg-console-bg-1") || !strings.Contains(c, "rounded-t-[6px]") {
		t.Errorf("active tab class = %q; want a folder tab joined to the card", c)
	}
	if c := repos.Attr("class"); !strings.Contains(c, "cursor-pointer") || !strings.Contains(c, "hover:bg-console-bg-1/60") {
		t.Errorf("inactive tab class = %q; want a pointer and a hover state", c)
	}
	doc.Assert(`[data-dashboard-card] form#dashboard-reviews-toolbar input[type="hidden"][name="view"][value="reviews"]`, `[data-dashboard-card] #dashboard-reviews`,
		`[data-dashboard-card] form#dashboard-reviews-toolbar #dashboard-review-filters[role="group"] input[name="filter"]`)
	doc.AssertNone(`#dashboard-repos`, `h2`, `[data-dashboard-card] [role="tablist"]`)

	sw.View = views.DashboardViewRepos
	doc = render(views.DashboardTable{View: views.DashboardViewRepos, Switch: sw, Repos: views.DashboardRepoList{BaseURL: "/alice", Page: 1, TotalPages: 1}})
	doc.Assert(`section#dashboard-table[data-dashboard-view="repos"]`, `#dashboard-repos`, `a[data-dashboard-view-tab="Repositories"][aria-selected="true"]`,
		`form#dashboard-repo-toolbar input[type="hidden"][name="view"][value="repos"]`)
	if c := doc.One(`a[data-dashboard-view-tab="Reviews"]`).All("span")[1]; !strings.Contains(c.Attr("class"), blue) {
		t.Errorf("the Reviews count should stay blue while stacks need you: %q", c.Attr("class"))
	}
	sw.ReviewCount = 0
	doc = render(views.DashboardTable{View: views.DashboardViewRepos, Switch: sw, Repos: views.DashboardRepoList{BaseURL: "/alice", Page: 1, TotalPages: 1}})
	if c := doc.One(`a[data-dashboard-view-tab="Reviews"]`).All("span")[1]; strings.Contains(c.Attr("class"), blue) {
		t.Errorf("a zero Reviews count is blue: %q", c.Attr("class"))
	}
	doc.AssertNone(`#dashboard-reviews`, `section[data-tour="demo-queue"]`)

	plain := render(views.DashboardTable{View: views.DashboardViewRepos, Repos: views.DashboardRepoList{BaseURL: "/acme", Page: 1, TotalPages: 1}})
	plain.AssertText(`section#dashboard-table > div > h2`, "Repositories")
	plain.AssertNone(`[role="tablist"]`, `input[name="view"]`)
}

// TestDashboardReviewCards pins the rows' stack cards: an empty slot per
// open stack keyed by repo and branch, one loader for the page, and the
// fragment filling each slot out of band with the repo page's card.
func TestDashboardReviewCards(t *testing.T) {
	l := reviewsList()
	// Two repos with the same branch name keep distinct slots.
	twin := l.Rows[1]
	twin.Namespace, twin.Name, twin.Branch, twin.Group.BranchName = "alice", "pay", "checkout", "checkout"
	l.Rows = append(l.Rows, twin)
	l.CardsURL = views.DashboardStackCardsURL([]string{"alice/pay:add-auth", "acme/web:checkout", "alice/pay:checkout"})
	html, doc := renderReviews(t, l)
	if strings.Contains(html, "<script") {
		t.Error("the Reviews region carries a script; swapped fragments must not")
	}
	doc.Assert(`[data-stack-cards-loader][hidden][hx-get="/-/dashboard/stack-cards?s=alice%2Fpay%3Aadd-auth&s=acme%2Fweb%3Acheckout&s=alice%2Fpay%3Acheckout"][hx-trigger="mouseenter once from:#dashboard-reviews, focusin once from:#dashboard-reviews"][hx-swap="none"]`)
	for _, k := range [][3]string{{"alice", "pay", "add-auth"}, {"acme", "web", "checkout"}, {"alice", "pay", "checkout"}} {
		slot := doc.One(`[data-dashboard-review="` + k[0] + "/" + k[1] + ":" + k[2] + `"] #` + views.StackCardID(k[0], k[1], k[2]) + `[data-testid="dashboard-stack-card"]`)
		if slot.Has("*") {
			t.Errorf("slot %v rendered card content; cards load lazily", k)
		}
		// dashboard-cards.js places the slot at the pointer and opens it with
		// data-open; CSS alone never shows it, and one column hides it.
		if c := slot.Attr("class"); !strings.Contains(c, "fixed") || !strings.Contains(c, "data-open:visible") || !strings.Contains(c, "max-console:hidden") || strings.Contains(c, "group-hover") || strings.Contains(c, "left-full") {
			t.Errorf("slot class = %q; want a fixed slot opened by data-open, hidden on one column", c)
		}
	}
	if n := doc.Count(`[data-testid="dashboard-stack-card"]`); n != 4 {
		t.Errorf("card slots = %d; want 4 (no slot for the uncovered branch or the landed stack)", n)
	}

	var buf bytes.Buffer
	cards := []views.DashboardStackCard{
		{Namespace: "alice", Name: "pay", Group: l.Rows[0].Group},
		{Namespace: "acme", Name: "web", Group: views.RepoHomeBranchGroup{BranchName: "checkout", Description: "One page checkout.\n\nMore.", LastActivity: "4d",
			Reviews: []views.RepoHomeReview{{ReviewID: "R11", Title: "checkout: one page", CheckState: "pending"}}}},
	}
	if err := views.DashboardStackCards(cards).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render cards: %v", err)
	}
	frag := htmltest.Parse(t, buf.String())
	frag.One(`#`+views.StackCardID("alice", "pay", "add-auth")+`[hx-swap-oob="innerHTML"]`).AssertText(`[data-stack-card-lgtm]`, "Needs an LGTM: R24.")
	web := frag.One(`#` + views.StackCardID("acme", "web", "checkout") + `[hx-swap-oob="innerHTML"]`)
	web.AssertText(`[data-stack-card-status]`, "CI running · needs LGTM")
	web.AssertText(`[data-stack-card-summary]`, "One page checkout.")
	web.AssertText(`[data-stack-card-pushed]`, "pushed 4d ago")
	web.AssertText(`[data-stack-card-ci]`, "CI running on R11.")
}

// TestDashboardSideView pins the side column's view-dependent part: the
// chip legend on Reviews, and on Repositories nothing (hidden, but present
// for the next switch; the queue lives in the top bar). The out-of-band
// copy carries hx-swap-oob.
func TestDashboardSideView(t *testing.T) {
	render := func(tbl views.DashboardTable, oob bool) (string, htmltest.Node) {
		t.Helper()
		var buf bytes.Buffer
		if err := views.DashboardSideView(tbl, oob).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String(), htmltest.Parse(t, buf.String())
	}

	html, doc := render(views.DashboardTable{View: views.DashboardViewRepos}, false)
	side := doc.One(`#dashboard-side-view`)
	if _, hidden := side.LookupAttr("hidden"); !hidden || side.Has("section") {
		t.Errorf("Repositories should leave the slot hidden and empty: %s", side.HTML())
	}
	if strings.Contains(html, "hx-swap-oob") {
		t.Error("the in-page side view carries hx-swap-oob")
	}

	_, doc = render(views.DashboardTable{View: views.DashboardViewRepos}, true)
	empty := doc.One(`#dashboard-side-view[hx-swap-oob="true"]`)
	if _, hidden := empty.LookupAttr("hidden"); !hidden || empty.Has("section") {
		t.Errorf("the out-of-band Repositories copy should be hidden and empty: %s", empty.HTML())
	}

	html, doc = render(views.DashboardTable{View: views.DashboardViewReviews}, false)
	if strings.Contains(html, "—") {
		t.Error("the chip legend carries an em-dash")
	}
	if _, hidden := doc.One(`#dashboard-side-view`).LookupAttr("hidden"); hidden {
		t.Error("the side view is hidden on Reviews")
	}
	legend := doc.One(`#dashboard-side-view [data-dashboard-chip-legend]`)
	for _, want := range []string{"passed", "running", "failing", "needs LGTM", "approved", "approved with checks passing"} {
		if !strings.Contains(legend.Text(), want) {
			t.Errorf("chip legend missing %q: %q", want, legend.Text())
		}
	}
	// The samples are toned like the rows' chips: hue from CI, fill from
	// approval, solid only when approved with CI passed.
	if n := legend.Count(`[data-ci][data-lgtm]`); n != 6 {
		t.Errorf("chip legend has %d sample chips, want 6", n)
	}
	for _, c := range legend.All(`[data-ci="running"][data-lgtm="all"]`) {
		if cls := c.Attr("class"); !strings.Contains(cls, "bg-console-amber/12") {
			t.Errorf("approved, CI running sample should be amber-tinted: %q", cls)
		}
	}
	for _, c := range legend.All(`[data-ci="passed"][data-lgtm="all"]`) {
		if cls := c.Attr("class"); !strings.Contains(cls, "bg-console-add ") && !strings.HasSuffix(cls, "bg-console-add") {
			t.Errorf("approved, CI passed sample should be solid green: %q", cls)
		}
	}
}
