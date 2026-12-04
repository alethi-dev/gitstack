package views

import (
	"bytes"
	"context"
	"testing"

	"github.com/a-h/templ"

	"github.com/alethi-dev/gitstack/ui/htmltest"
)

// probe is rendered markdown with a same-site link, the kind a boosted click
// would turn into an htmx request.
const probe = `<p><a href="/acme/web/raw-probe">probe</a></p>`

// TestUserContentOptsOutOfHtmx pins that every element holding rendered
// markdown or repo HTML carries userContentAttrs, so a link in it is never
// boosted and htmx processes nothing inside it.
func TestUserContentOptsOutOfHtmx(t *testing.T) {
	t.Parallel()
	readme := RepoHomeReadme{Path: "README.md", URL: "/acme/web/blob/main/README.md", HTML: probe, Found: true}
	review := ReviewPageData{DescriptionHTML: probe, StackDescriptionHeadHTML: probe, StackDescriptionHTML: probe}
	cases := []struct {
		name  string
		c     templ.Component
		links int
	}{
		{"repo README", RepoHome(RepoHomeData{Namespace: "acme", Name: "web", ReadmeBranch: "main", Readme: readme}), 1},
		{"tree README", TreePage(TreePageData{CodeBrowseShellData: CodeBrowseShellData{Namespace: "acme", Name: "web", Rev: "main"}, Readme: readme}), 1},
		{"blob markdown preview", BlobPage(BlobPageData{CodeBrowseShellData: CodeBrowseShellData{Namespace: "acme", Name: "web", Rev: "main", Path: "doc.md"}, Preview: true, MarkdownHTML: probe}), 1},
		{"issue body and comments", IssueDetail(IssueDetailData{
			Namespace: "acme", Name: "web", Issue: IssueRow{Ref: "#1", Title: "t", State: "open"},
			BodyHTML: probe, Comments: []IssueCommentRow{{Author: "eve", BodyHTML: probe}},
		}), 2},
		{"branch stack description", branchStackDescription("acme", "web", "feature", &BranchStack{BranchName: "feature", DescriptionHTML: probe}), 1},
		{"review description", reviewDescription(review), 1},
		{"review stack description", reviewStackDescription(review), 2},
		{"CLA text", reviewCLANotices(ReviewCLA{Path: "CLA.md", URL: "/acme/web/blob/main/CLA.md", CanAgree: true, Mine: true, HTML: probe}), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			if err := tc.c.Render(context.Background(), &buf); err != nil {
				t.Fatalf("render: %v", err)
			}
			doc := htmltest.Parse(t, buf.String())
			all := doc.Count(`a[href="/acme/web/raw-probe"]`)
			guarded := doc.Count(`[hx-disable][hx-boost="false"] a[href="/acme/web/raw-probe"]`)
			if all != tc.links || guarded != tc.links {
				t.Errorf("probe links = %d, under hx-disable = %d, want %d of each\n--- HTML ---\n%s", all, guarded, tc.links, buf.String())
			}
		})
	}
}

// TestIssueMarkdownPreviewOptsOutOfHtmx pins the composer's Preview pane,
// which issues.js fills with the server's rendering of the draft.
func TestIssueMarkdownPreviewOptsOutOfHtmx(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	d := IssueDetailData{Namespace: "acme", Name: "web", Issue: IssueRow{Ref: "#1", Title: "t", State: "open"}, CanComment: true}
	if err := IssueDetail(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	htmltest.Parse(t, buf.String()).Assert(`[data-issue-md-preview][hx-disable][hx-boost="false"]`)
}
