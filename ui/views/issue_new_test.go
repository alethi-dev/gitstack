package views_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func renderIssueNew(t *testing.T, d views.IssueNewData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	if err := views.IssueNew(d).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	return htmltest.Parse(t, buf.String())
}

// The form posts to the API; a choice of trackers shows the source picker
// with the default checked, and only a writer gets the label and assignee
// pickers.
func TestIssueNewForm(t *testing.T) {
	t.Parallel()
	d := views.IssueNewData{
		Namespace: "demo", Name: "acme-pay", ListURL: "/demo/acme-pay/issues", APIPath: "/api/v1/repos/demo/acme-pay/issues", Viewer: "dev",
		Creators: []views.IssueCreatorChoice{{Kind: "gitstack", Label: "GitStack", Default: true, Assigns: true}, {Kind: "github", Label: "GitHub"}},
	}
	doc := renderIssueNew(t, d)
	doc.Assert("form[data-issue-form][data-api='/api/v1/repos/demo/acme-pay/issues']", "input[name=title][required]", "textarea[name=body]",
		"[data-testid=issue-new-source] input[value=gitstack][checked][data-assigns]", "[data-testid=issue-new-source] input[value=github]",
		"script[src^='/static/issues.js']")
	doc.AssertNone("[data-issue-pick]", "main .rounded-full")

	d.Creators = d.Creators[:1]
	d.CanTag = true
	d.RepoLabels = []views.IssueLabel{{Name: "bug", Tint: "--lh: 20; --lc: 0.14"}}
	d.Assignable = []views.IssuePerson{{Handle: "dev"}, {Handle: "dev2"}}
	doc = renderIssueNew(t, d)
	doc.AssertNone("[data-testid=issue-new-source]")
	doc.Assert("input[type=hidden][name=tracker][value=gitstack]", "[data-issue-pick=label] [data-issue-pick-name=bug] input[value=bug]",
		"[data-issue-pick=assignee] input[value=dev2]")
	doc.AssertNone("[data-issue-pick][data-api]")
}
