package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestReviewStylesheetLinkedFromReviewSurfacesOnly pins where
// /static/review.css loads: in the <body> of the pages that render the review
// surfaces (a boosted navigation swaps only the body, so a <head> link would
// never reach them from another page), next to a gated region, and nowhere
// else.
func TestReviewStylesheetLinkedFromReviewSurfacesOnly(t *testing.T) {
	link := `<link rel="stylesheet" href="` + ui.AssetURL("review.css") + `">`
	render := func(t *testing.T, c templ.Component) string {
		t.Helper()
		var buf bytes.Buffer
		if err := c.Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String()
	}
	for _, tc := range []struct {
		name string
		html string
	}{
		{"review", render(t, views.Review(views.ReviewPageData{
			Repo: "dev/sandbox", Namespace: "dev", Name: "sandbox", ReviewID: "R1",
			PatchsetNum: 1, Title: "t", Status: "open", BranchName: "feat",
			BaseBranch: "main", BaseLabel: "main", BaseKey: "branch", AuthorHandle: "dev",
		}))},
		{"commit detail", render(t, views.CommitDetail(views.CommitDetailData{
			Namespace: "dev", Name: "sandbox", Repo: "dev/sandbox", SHA: "abc123", ShortSHA: "abc123",
		}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Index(tc.html, "<body")
			at := strings.Index(tc.html, link)
			if at < 0 {
				t.Fatalf("missing %q", link)
			}
			if body < 0 || at < body {
				t.Errorf("review.css link is not inside <body>")
			}
			if !strings.Contains(tc.html, "data-review-css-gate") {
				t.Errorf("no data-review-css-gate region for review.css to reveal")
			}
		})
	}
	if html := renderRepoHome(t, views.RepoHomeData{Namespace: "dev", Name: "sandbox"}); strings.Contains(html, "/static/review.css") {
		t.Errorf("repo home links review.css; only review surfaces should")
	}
}
