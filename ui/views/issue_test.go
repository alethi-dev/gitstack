package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func renderIssue(t *testing.T, d views.IssueDetailData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	if err := views.IssueDetail(d).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	return htmltest.Parse(t, buf.String())
}

func issueDetail() views.IssueDetailData {
	return views.IssueDetailData{
		Namespace: "demo", Name: "acme-pay", ListURL: "/demo/acme-pay/issues", Viewer: "demo", APIPath: "/api/v1/repos/demo/acme-pay/issues/12",
		Issue: views.IssueRow{
			Ref: "#12", Title: "Login form drops the CSRF token on retry", State: "open", Author: "robin",
			Labels:  []views.IssueLabel{{Name: "bug", Tint: "--lh: 20; --lc: 0.14"}},
			Source:  views.IssueSource{Kind: "github", Label: "GitHub", Ref: "acme/acme-pay#12", URL: "https://github.com/acme/acme-pay/issues/12"},
			Updated: "2h ago", UpdatedTitle: "2026-11-24 08:40 UTC",
		},
		BodyHTML: "<p>body</p>", Created: "2d ago", CreatedTitle: "2026-11-22 09:12 UTC",
		Comments: []views.IssueCommentRow{{Author: "demo", BodyHTML: "<p>Reproduced.</p>", When: "1d ago", ViaGitStack: true}},
	}
}

// The rail names the state, the labels and the source; Linked review shows
// only with a link. A reader sees no composer; a writer gets close buttons
// for an open issue and reopen for a closed one.
func TestIssueDetailRail(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	doc := renderIssue(t, d)
	doc.AssertNone("[data-testid=issue-linked-review]", "#issue-actions", "main script", "main .rounded-full")
	rail := doc.One("[data-testid=issue-rail]")
	for _, want := range []string{"Open", "updated 2h ago", "bug", "GitHub", "acme/acme-pay#12"} {
		if !strings.Contains(rail.Text(), want) {
			t.Errorf("rail %q lacks %q", rail.Text(), want)
		}
	}
	if n := doc.Count("[data-testid=issue-chain] .iss-r-item"); n != 2 {
		t.Errorf("chain items = %d, want body + 1 comment", n)
	}
	if !strings.Contains(doc.One("[data-testid=issue-comment]").Text(), "via GitStack") {
		t.Error("GitStack comment lacks its tag")
	}

	d.Issue.Link = &views.IssueLinkedReview{ReviewID: "R24", Title: "auth: login UI", URL: "/r", Note: "needs LGTM"}
	d.CanWrite, d.CanComment, d.CanClose = true, true, true
	doc = renderIssue(t, d)
	doc.AssertText("[data-testid=issue-linked-review] small", "needs LGTM")
	doc.Assert(`#issue-actions [data-body='{"state":"closed","reason":"completed"}']`, `#issue-actions [data-body='{"state":"closed","reason":"not_planned"}']`)
	// Close posts through issues.js, which sends the box's text first.
	doc.Assert(`#issue-actions [data-issue-state='/api/v1/repos/demo/acme-pay/issues/12'][data-body='{"state":"closed","reason":"completed"}']`)
	doc.AssertNone(`#issue-actions [data-body][data-api-post]`)

	d.Issue.State, d.Issue.StateReason, d.Issue.Closed = "closed", "not_planned", "3w ago"
	doc = renderIssue(t, d)
	if !strings.Contains(doc.One("[data-testid=issue-rail]").Text(), "Not planned") {
		t.Error("rail does not say Not planned")
	}
	doc.Assert(`#issue-actions [data-body='{"state":"open","reason":""}']`)
}

// A reader who may comment but not close gets the composer alone; a
// signed-out reader of a tracker that takes readers' comments gets the
// sign-in link.
func TestIssueDetailReaderActions(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.CanComment = true
	doc := renderIssue(t, d)
	doc.Assert(`#issue-actions [data-issue-comment='/api/v1/repos/demo/acme-pay/issues/12']`, "#issue-actions [data-issue-post-error][hidden][role=alert]")
	doc.AssertNone(`#issue-actions [data-body]`, "#issue-actions [data-api-post]")
	// The composer previews its Markdown, so the page loads the script
	// that drives the tabs, for a reader too.
	doc.Assert("script[src^='/static/issues.js']", "#issue-actions [data-issue-md] textarea[data-issue-md-input]",
		"#issue-actions [data-issue-md-tab=write][aria-selected=true]", "#issue-actions [data-issue-md-preview][hidden]")
	d.CanComment, d.SignInURL = false, "/login?next=x"
	doc = renderIssue(t, d)
	doc.Assert("a[data-testid=issue-sign-in][href='/login?next=x']")
}

// A writer on an issue the tracker edits here gets the label and assignee
// pickers, which patch the issue's API path; others see the chips alone.
func TestIssueDetailPickers(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.Issue.Assignees = []views.IssuePerson{{Handle: "dev"}}
	doc := renderIssue(t, d)
	doc.AssertNone("[data-issue-pick]", "script[src^='/static/issues.js']")
	doc.Assert("[data-testid=issue-assignees]")
	d.Editable, d.CanWrite = true, true
	d.RepoLabels = []views.IssueLabel{{Name: "bug"}, {Name: "docs"}}
	d.Assignable = []views.IssuePerson{{Handle: "dev"}, {Handle: "dev2"}}
	doc = renderIssue(t, d)
	doc.Assert("script[src^='/static/issues.js']",
		"[data-issue-pick=label][data-api][data-api-path='/api/v1/repos/demo/acme-pay/issues/12'] input[value=bug][checked]",
		"[data-issue-pick=label] input[value=docs]:not([checked])",
		"[data-issue-pick=assignee] input[value=dev][checked]", "[data-issue-pick=assignee] input[value=dev2]")
	doc.Assert("[data-issue-pick=label] [data-issue-pick-create][hidden]")
	doc.AssertNone("[data-issue-pick=assignee] [data-issue-pick-create]")
	// Both pickers' boxes are the console's checkbox, not the browser's.
	doc.AssertNone("[data-issue-pick-box]:not(.gs-check)")
}

// Each card on the chain shows its author's picture over their initial,
// as does an assignee; with no picture the initial stands alone.
func TestIssueDetailAvatars(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.Issue.AuthorAvatarURL = "https://avatars.example/robin"
	d.Comments[0].AuthorAvatarURL = "https://avatars.example/demo"
	d.Issue.Assignees = []views.IssuePerson{{Handle: "dev", AvatarURL: "https://avatars.example/dev"}}
	d.CanComment, d.ViewerAvatarURL = true, "https://avatars.example/demo"
	doc := renderIssue(t, d)
	doc.Assert(
		"[data-testid=issue-chain] > .iss-r-item:first-child .iss-r-av img[src='https://avatars.example/robin'][data-remove-on-error]",
		"[data-testid=issue-comment] .iss-r-av img[src='https://avatars.example/demo']",
		"#issue-actions .iss-r-av img[src='https://avatars.example/demo']",
		"[data-testid=issue-assignees] .iss-av-sm img[src='https://avatars.example/dev']",
	)
	d.Issue.AuthorAvatarURL = ""
	doc = renderIssue(t, d)
	doc.AssertText("[data-testid=issue-chain] > .iss-r-item:first-child .iss-r-av", "R")
	doc.AssertNone("[data-testid=issue-chain] > .iss-r-item:first-child .iss-r-av img")
}

// An open stack shows in the rail as the review header and /stacks show
// it: its branch, a block per review with how many are approved, its top
// review's chip and title, and its status in words.
func TestIssueDetailRailStack(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.Issue.Ref = "I1"
	d.Issue.Link = &views.IssueLinkedReview{Branch: "add-auth", ReviewID: "R22", URL: "/demo/acme-pay/reviews/R22",
		Stack: &views.StacksRow{
			Group: views.RepoHomeBranchGroup{BranchName: "add-auth", BranchURL: "/demo/acme-pay/tree/add-auth", Reviews: []views.RepoHomeReview{
				{ReviewID: "R22", Title: "auth: session store", URL: "/demo/acme-pay/reviews/R22", HasLGTM: true, LGTMs: 1},
				{ReviewID: "R23", Title: "auth: middleware", URL: "/demo/acme-pay/reviews/R23", HasLGTM: true, LGTMs: 1},
				{ReviewID: "R24", Title: "auth: login UI", URL: "/demo/acme-pay/reviews/R24", CheckState: "pending"},
			}},
			Status: views.StacksStatusNeedsYou, Reviews: 3, Approved: 2,
		}}
	doc := renderIssue(t, d)
	sec := "[data-testid=issue-linked-review]"
	doc.AssertText(sec+" h2", "Stack")
	doc.AssertText(sec+" .iss-r-stackname", "add-auth")
	if n := doc.Count(sec + " .c__rv-segs a.is-ok"); n != 2 {
		t.Errorf("approved blocks = %d, want 2", n)
	}
	doc.Assert(sec + " .c__rv-segs a.is-need[href='/demo/acme-pay/reviews/R24']")
	doc.AssertText(sec+" .iss-r-ribbon .iss-r-sub", "2 of 3 approved")
	doc.AssertText(sec+" [data-stack-title]", "auth: login UI")
	doc.AssertText(sec+" [data-testid=stacks-status]", "Needs your review")
	doc.AssertText(sec+" small", "closes I1 when it lands")
}

// One Close issue menu holds the reasons; Duplicate of shows only where
// the tracker closes duplicates, and searches the repo's issues. A
// duplicate's rail names the issue it repeats.
func TestIssueDetailCloseMenu(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.CanWrite, d.CanComment, d.CanClose = true, true, true
	doc := renderIssue(t, d)
	doc.AssertText("[data-testid=issue-close] summary", "Close issue")
	if n := doc.Count("[data-testid=issue-close] [role=menuitem]"); n != 2 {
		t.Errorf("reasons = %d, want Completed and Not planned", n)
	}
	doc.AssertNone("[data-issue-dup]", "#issue-actions > .iss-r-card .iss-r-card-foot > button[data-issue-state]")

	d.CanDuplicate, d.IssuesAPI = true, "/api/v1/repos/demo/acme-pay/issues"
	doc = renderIssue(t, d)
	doc.AssertText("[data-issue-dup-open]", "Duplicate of")
	doc.Assert("[data-issue-dup][data-api='/api/v1/repos/demo/acme-pay/issues'][data-self='#12'][data-state-api='/api/v1/repos/demo/acme-pay/issues/12'] [data-issue-dup-input]")

	d.Issue.State, d.Issue.StateReason = "closed", "duplicate"
	d.Issue.DuplicateOf = &views.IssueRef{Ref: "#4", Title: "Conversions drift by a cent on JPY", URL: "/demo/acme-pay/issues/4"}
	doc = renderIssue(t, d)
	doc.Assert("[data-testid=issue-rail] svg[aria-label=Duplicate]")
	doc.AssertText("[data-testid=issue-duplicate-of]", "of #4 Conversions drift by a cent on JPY")
	doc.Assert("[data-testid=issue-duplicate-of] a[href='/demo/acme-pay/issues/4']")
	doc.AssertNone("[data-testid=issue-close]")
}

// On a phone the rail folds to a summary over the chain: the state, the
// stack's chip and status, the assignees and the labels.
func TestIssueDetailFold(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.Issue.Assignees = []views.IssuePerson{{Handle: "robin"}}
	d.Issue.Link = &views.IssueLinkedReview{Branch: "add-auth", ReviewID: "R24", URL: "/r",
		Stack: &views.StacksRow{Group: views.RepoHomeBranchGroup{Reviews: []views.RepoHomeReview{{ReviewID: "R24", URL: "/r", CheckState: "pending"}}},
			Status: views.StacksStatusNeedsYou, Reviews: 1}}
	doc := renderIssue(t, d)
	fold := "details[data-testid=issue-fold]:not([open]) summary"
	doc.Assert(fold+" svg[aria-label=Open]", fold+" [data-testid=repo-stack-status]", fold+" [data-testid=issue-assignees]", fold+" .iss-tint")
	doc.AssertText(fold+" [data-testid=stacks-status]", "Needs your review")
	doc.AssertText(fold+" .iss-r-fold-more", "Details")
	doc.Assert("[data-testid=issue-fold] + .iss-r-grid > [data-testid=issue-rail]")
}

// Anyone copies the issue's reference; one who may edit it changes the
// title and the description in place, from the text as written.
func TestIssueDetailCopyAndEdit(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	doc := renderIssue(t, d)
	doc.Assert("[data-testid=issue-copy-ref][data-copy-text='#12'][data-copy-icon]")
	doc.AssertText("h1", "Login form drops the CSRF token on retry")
	doc.AssertNone("[data-issue-edit-title]", "[data-issue-title-form]", "[data-issue-edit]", "[data-issue-edit-open]")

	d.CanEdit, d.Body = true, "**Steps**\n1. Log in"
	doc = renderIssue(t, d)
	doc.Assert("h1 [data-issue-edit-title][aria-label='Edit title']",
		"form[data-issue-title-form][hidden][data-api='/api/v1/repos/demo/acme-pay/issues/12'] input[name=title][value='Login form drops the CSRF token on retry']",
		"[data-issue-edit][hidden][data-api='/api/v1/repos/demo/acme-pay/issues/12'][data-field=body]",
		"[data-issue-edit-open][aria-label='Edit description']", "script[src^='/static/issues.js']")
	if !strings.Contains(doc.HTML(), "<textarea rows=\"6\" aria-label=\"Description editor\" data-issue-md-input=\"\" data-issue-edit-input=\"\">**Steps**\n1. Log in</textarea>") {
		t.Error("the editor does not hold the text as written")
	}
}

// A comment's author edits it in place and deletes it; a writer deletes
// it too; an edited comment says so.
func TestIssueDetailCommentTools(t *testing.T) {
	t.Parallel()
	d := issueDetail()
	d.CanComment = true
	d.Comments[0].ID, d.Comments[0].APIPath = "01C", "/api/v1/repos/demo/acme-pay/issues/12/comments/01C"
	doc := renderIssue(t, d)
	doc.AssertNone("[data-testid=issue-comment-edit]", "[data-testid=issue-comment-delete]")

	d.Comments[0].CanEdit, d.Comments[0].CanDelete, d.Comments[0].Body, d.Comments[0].Edited = true, true, "Reproduced.", true
	doc = renderIssue(t, d)
	c := "[data-testid=issue-comment]"
	doc.Assert(c+" [data-testid=issue-comment-edit][data-issue-edit-open]",
		c+" [data-testid=issue-comment-delete][data-issue-comment-delete='/api/v1/repos/demo/acme-pay/issues/12/comments/01C']",
		c+" [data-issue-edit][hidden][data-api='/api/v1/repos/demo/acme-pay/issues/12/comments/01C'][data-field=body]")
	if !strings.Contains(doc.One(c+" .iss-r-card-head").Text(), "edited") {
		t.Error("an edited comment does not say so")
	}

	d.Comments[0].CanEdit = false
	doc = renderIssue(t, d)
	doc.Assert(c + " [data-testid=issue-comment-delete]")
	doc.AssertNone(c+" [data-testid=issue-comment-edit]", c+" [data-issue-edit]")
}
