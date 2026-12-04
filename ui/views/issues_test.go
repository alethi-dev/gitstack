package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func issueListData(showLinks bool) views.IssueListData {
	d := views.IssueListData{
		Namespace: "demo", Name: "acme-pay", BaseURL: "/demo/acme-pay/issues",
		State: views.IssuesStateOpen, ShowLinks: showLinks, IDWidth: 3,
		Total: 2, TotalKnown: true, From: 1, To: 2,
		Tabs: []views.IssueTab{
			{Key: "open", Label: "Open", URL: "/demo/acme-pay/issues", Count: 2, Active: true},
			{Key: "closed", Label: "Closed", URL: "/demo/acme-pay/issues?state=closed", Count: 1},
			{Key: "all", Label: "All", URL: "/demo/acme-pay/issues?state=all", Count: 3},
		},
		Issues: []views.IssueRow{
			{Ref: "#14", Title: "Customer emails are not unique", State: "open", Author: "priya", URL: "/demo/acme-pay/issues/14",
				Labels:  []views.IssueLabel{{Name: "bug", Tint: "--lh: 20; --lc: 0.14"}, {Name: "customers"}},
				Updated: "40m ago", UpdatedTitle: "2026-11-24 10:20 UTC", Opened: "Nov 24"},
			{Ref: "#12", Title: "Login form drops the CSRF token on retry", State: "open", Author: "robin", URL: "/demo/acme-pay/issues/12",
				Comments: 4, Updated: "2h ago"},
		},
	}
	if showLinks {
		d.Issues[1].Link = &views.IssueLinkedReview{ReviewID: "R24", Title: "auth: login UI", URL: "/demo/acme-pay/reviews/R24"}
	}
	return d
}

func renderIssues(t *testing.T, d views.IssueListData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	if err := views.IssuesList(d).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	return htmltest.Parse(t, buf.String())
}

// Without link data the list has no Stack column; tabs carry their
// counts, labels their tint, and the time its exact value on hover.
func TestIssuesListWithoutLinks(t *testing.T) {
	t.Parallel()
	doc := renderIssues(t, issueListData(false))
	doc.AssertNone(".iss-r-row.is-linked", "[data-issues-tab=linked]", "main .rounded-full", "main script:not([src*='issues.js'])")
	doc.AssertText("[data-issues-tab=open]", "Open 2")
	doc.AssertText("[data-issues-tab=all]", "All 3")
	if got := doc.All("[data-issue='#14'] .iss-tint")[0].Attr("style"); got != "--lh: 20; --lc: 0.14" {
		t.Errorf("bug chip style = %q", got)
	}
	if _, ok := doc.All("[data-issue='#14'] .iss-tint")[1].LookupAttr("style"); ok {
		t.Error("a label with no color got a tint")
	}
	// The byline leads with the author's avatar, their initial when there
	// is no picture.
	doc.AssertText("[data-issue='#14'] .iss-r-sub", "P priya opened Nov 24")
	doc.AssertText("[data-issue='#14'] .iss-r-sub .iss-av-sm", "P")
	if got := doc.One("[data-issue='#14'] [title]").Attr("title"); got != "2026-11-24 10:20 UTC" {
		t.Errorf("time title = %q", got)
	}
	if got := doc.One("[data-testid=issues-list]").Attr("style"); got != "--iss-idw: 3" {
		t.Errorf("id width style = %q", got)
	}
}

// With link data the column shows, a linked row names its review, and a row
// with none shows a dash.
func TestIssuesListWithLinks(t *testing.T) {
	t.Parallel()
	doc := renderIssues(t, issueListData(true))
	doc.Assert(".iss-r-row.is-head.is-linked", "[data-issue='#12'] a[href='/demo/acme-pay/reviews/R24']")
	if !strings.Contains(doc.One("[data-issue='#12']").Text(), "R24") {
		t.Error("linked row does not name its review")
	}
}

// A tab with nothing on it shows the dashed empty box; a repo with no
// issues at all says how to file the first, on the page or with gs; a
// filter that matches nothing says what it looked for, with a way back.
func TestIssuesListEmpty(t *testing.T) {
	t.Parallel()
	d := issueListData(false)
	d.Issues, d.Total, d.From, d.To, d.EmptyMessage = nil, 0, 0, 0, "No closed issues."
	doc := renderIssues(t, d)
	doc.AssertText("div[data-testid=issues-empty]", "No closed issues.")

	d.FirstIssue, d.NewIssueURL = true, "/demo/acme-pay/issues/new"
	doc = renderIssues(t, d)
	doc.AssertText("[data-testid=issues-first] .iss-empty-title", "No issues yet")
	doc.Assert("[data-testid=issues-first] a.gs-btn-primary[href='/demo/acme-pay/issues/new']",
		`[data-testid=issues-first-copy][data-copy-text='gs issue create -t "..."']`)
	doc.AssertNone("[data-testid=issues-empty]")

	d.FirstIssue, d.Filtered, d.ClearURL = false, true, "/demo/acme-pay/issues"
	d.NoMatch = views.IssueNoMatch{Lead: "No open issues with", Label: &views.IssueLabel{Name: "flaky", Tint: "--lh: 90; --lc: 0.12"}, Tail: "assigned to you"}
	doc = renderIssues(t, d)
	doc.AssertText("[data-testid=issues-no-match]", "No open issues with flaky assigned to you")
	doc.Assert("[data-testid=issues-no-match] .iss-tint[style]", "a[data-testid=issues-clear][href='/demo/acme-pay/issues']")
}

// With more than one source the list offers a source filter, rows carry
// their source chip, and a source that did not answer gets a line.
func TestIssuesListSources(t *testing.T) {
	t.Parallel()
	d := issueListData(false)
	doc := renderIssues(t, d)
	doc.AssertNone("[data-testid=issues-filter-source]", ".iss-src", "[data-testid=issues-unavailable]")
	d.Issues[0].Source = views.IssueSource{Kind: "github", Label: "GitHub"}
	d.Issues[1].Source = views.IssueSource{Kind: "gitstack", Label: "GitStack", Builtin: true}
	d.Issues[1].Assignees = []views.IssuePerson{{Handle: "robin", AvatarURL: "https://avatars.example/robin"}, {Handle: "maya"}}
	d.Sources = []views.IssueSourceTab{{Label: "All sources", URL: "/i", Active: true}, {Kind: "gitstack", Label: "GitStack", URL: "/i?source=gitstack"}, {Kind: "github", Label: "GitHub", URL: "/i?source=github"}}
	d.Menus = []views.IssueFilterMenu{{Key: "source", Label: "Source", ClearURL: "/i", Choices: []views.IssueFilterChoice{
		{Label: "GitStack", Kind: "gitstack", URL: "/i?source=gitstack"}, {Label: "GitHub", Kind: "github", URL: "/i?source=github"},
	}}}
	d.Unavailable = []string{"Linear"}
	d.NewIssueURL = "/demo/acme-pay/issues/new"
	doc = renderIssues(t, d)
	doc.Assert("[data-testid=issues-filter-source] a[data-issues-source=gitstack][href='/i?source=gitstack']", "[data-issue='#14'] .iss-src[data-issue-source=github]",
		"a[data-testid=issues-new][href='/demo/acme-pay/issues/new']")
	doc.AssertText("[data-testid=issues-unavailable]", "Linear unavailable")
	// Only a source other than the repo's own is marked on its rows.
	doc.AssertNone("[data-issue='#12'] .iss-src", "[data-issue='#14'] [data-testid=issue-assignees]")
	// The assignees column, and the copy a phone shows under the byline.
	avs := doc.All("[data-issue='#12'] [data-testid=issue-assignees]")
	if len(avs) != 2 || avs[0].Attr("title") != "robin, maya" {
		t.Errorf("assignees = %d, title %q", len(avs), avs[0].Attr("title"))
	}
	doc.Assert("[data-issue='#12'] .iss-r-phone [data-testid=issue-assignees]")
	doc.Assert("[data-issue='#12'] [data-testid=issue-assignees] img[src='https://avatars.example/robin']")
	d.TotalKnown = false
	doc = renderIssues(t, d)
	doc.AssertText("[data-testid=issues-range]", "1-2")
}

// An open stack shows as the /stacks page shows it: its top review's
// status chip (not the review the issue was linked from), its branch, and
// its status in words.
func TestIssuesListOpenStackStatus(t *testing.T) {
	t.Parallel()
	d := issueListData(true)
	d.Issues[1].Link = &views.IssueLinkedReview{Branch: "add-auth", ReviewID: "R22", URL: "/demo/acme-pay/reviews/R22",
		Stack: &views.StacksRow{
			Group: views.RepoHomeBranchGroup{BranchName: "add-auth", Reviews: []views.RepoHomeReview{
				{ReviewID: "R22", URL: "/demo/acme-pay/reviews/R22", HasLGTM: true, LGTMs: 1},
				{ReviewID: "R24", URL: "/demo/acme-pay/reviews/R24", CheckState: "pending"},
			}},
			Status: views.StacksStatusNeedsYou, Reviews: 2, Approved: 1,
		}}
	doc := renderIssues(t, d)
	cell := "[data-issue='#12'] [data-testid=issue-stack]"
	doc.AssertText(cell+" [data-testid=repo-stack-status]", "CI running · needs LGTM: R24")
	doc.AssertText(cell+" .iss-stk-branch", "add-auth")
	doc.AssertText(cell+" [data-testid=stacks-status]", "Needs your review")
	if got := doc.One(cell).Attr("href"); got != "/demo/acme-pay/reviews/R24" {
		t.Errorf("stack cell links to %q, want the top review", got)
	}
}

// The quick views carry their counts and the picked one its current
// state; a picked filter shows on its menu's button with a link that
// drops it, and the search form carries the filters along.
func TestIssuesListFilters(t *testing.T) {
	t.Parallel()
	d := issueListData(false)
	d.Quick = []views.IssueQuickView{
		{Key: "mine", Label: "Mine", URL: "/i", Count: 2, Active: true},
		{Key: "unassigned", Label: "Unassigned", URL: "/i?assignee=none", Count: 11},
	}
	d.Menus = []views.IssueFilterMenu{
		{Key: "label", Label: "Label", Filter: "Filter labels", Value: "flaky", ValueTint: "--lh: 90; --lc: 0.12", ClearURL: "/i?assignee=demo",
			Choices: []views.IssueFilterChoice{{Label: "bug", URL: "/i?label=bug"}, {Label: "flaky", Tint: "--lh: 90; --lc: 0.12", URL: "/i?label=flaky", Active: true}}},
		{Key: "assignee", Label: "Assignee", Person: true, ClearURL: "/i",
			Choices: []views.IssueFilterChoice{{Label: "robin", URL: "/i?assignee=robin"}}},
	}
	d.Hidden = []views.IssueHiddenField{{Name: "label", Value: "flaky"}, {Name: "assignee", Value: "demo"}}
	d.Unassignable = []string{"GitHub"}
	doc := renderIssues(t, d)
	doc.AssertText("[data-issues-quick=mine][aria-current=page]", "Mine 2")
	doc.AssertText("[data-issues-quick=unassigned]", "Unassigned 11")
	doc.AssertText("[data-testid=issues-filter-label] summary", "label: flaky")
	doc.Assert("[data-testid=issues-filter-label] a.iss-fl-x[href='/i?assignee=demo']",
		"[data-testid=issues-filter-label] [data-issue-menu-name=flaky][aria-current=page]",
		"[data-testid=issues-filter-label] [data-issue-menu-filter]",
		"form[role=search] input[type=hidden][name=label][value=flaky]",
		"form[role=search] input[type=hidden][name=assignee][value=demo]")
	doc.AssertText("[data-testid=issues-filter-assignee] summary", "Assignee")
	doc.AssertNone("[data-testid=issues-filter-assignee] .iss-fl-x", "[data-testid=issues-filter-assignee] [data-issue-menu-filter]")
	doc.AssertText("[data-testid=issues-unassignable]", "GitHub issues are assigned on GitHub, so this view leaves them out")
}
