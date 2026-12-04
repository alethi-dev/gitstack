package views_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestGitHubStarsInRepoRows pins where a linked repo's star count shows: in
// the GitHub link of the dashboard row and the namespace repo list, with the
// exact count in the link's title and label, and nowhere for a repo whose
// count is 0 (no stars, or a private GitHub repo).
func TestGitHubStarsInRepoRows(t *testing.T) {
	list := views.DashboardRepoList{
		BaseURL: "/dev",
		Page:    1, TotalPages: 1, Total: 2, From: 1, To: 2,
		Rows: []views.DashboardRepoRow{
			{Namespace: "dev", Name: "starred", URL: "/dev/starred", GitHubURL: "https://github.com/dev/starred", GitHubStars: 1234},
			{Namespace: "dev", Name: "quiet", URL: "/dev/quiet", GitHubURL: "https://github.com/dev/quiet"},
		},
	}
	var buf bytes.Buffer
	if err := views.DashboardReposFragment(list).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := htmltest.Parse(t, buf.String())
	link := doc.One(`[data-dashboard-repo="dev/starred"] a[href="https://github.com/dev/starred"]`)
	if got := link.Attr("data-tip"); got != "Synced with GitHub - 1,234 stars" {
		t.Errorf("dashboard GitHub link title = %q", got)
	}
	if got := link.Attr("aria-label"); got != "starred on GitHub, 1,234 stars" {
		t.Errorf("dashboard GitHub link label = %q", got)
	}
	if got := link.One(`[data-github-stars="1234"]`).Text(); got != "1.2k" {
		t.Errorf("dashboard star count = %q; want 1.2k", got)
	}
	doc.One(`[data-dashboard-repo="dev/quiet"] a[href="https://github.com/dev/quiet"][data-tip="Synced with GitHub"]`)
	if n := doc.Count(`[data-github-stars]`); n != 1 {
		t.Errorf("dashboard star counts = %d; want 1 (starred repo only)", n)
	}

	data := baseReposPageData()
	data.Items = []views.ReposPageItem{
		{Name: "starred", URL: "/acme/starred", Visibility: "public", GitHubURL: "https://github.com/acme/starred", GitHubStars: 7},
		{Name: "quiet", URL: "/acme/quiet", Visibility: "public", GitHubURL: "https://github.com/acme/quiet"},
	}
	repos := htmltest.Parse(t, renderRepos(t, data))
	rl := repos.One(`a[href="https://github.com/acme/starred"]`)
	if got := rl.Attr("data-tip"); got != "Synced with GitHub - view repository - 7 stars" {
		t.Errorf("repo list GitHub link title = %q", got)
	}
	if got := rl.One(`[data-github-stars="7"]`).Text(); got != "7" {
		t.Errorf("repo list star count = %q; want 7", got)
	}
	if n := repos.Count(`[data-github-stars]`); n != 1 {
		t.Errorf("repo list star counts = %d; want 1 (starred repo only)", n)
	}
}

// TestRepoHomeGitHubLink pins the repo header's GitHub link: absent for an
// unlinked repo, labelled "GitHub" with no count, and showing the count when
// there is one.
func TestRepoHomeGitHubLink(t *testing.T) {
	base := views.RepoHomeData{Namespace: "dev", Name: "site", Visibility: "public"}
	if n := parseRepoHome(t, base).Count(`[data-testid="repo-github-link"]`); n != 0 {
		t.Errorf("unlinked repo shows %d GitHub links; want 0", n)
	}

	linked := base
	linked.GitHubURL = "https://github.com/dev/site"
	link := parseRepoHome(t, linked).One(`a[data-testid="repo-github-link"][href="https://github.com/dev/site"][target="_blank"]`)
	if got := link.Text(); got != "GitHub" {
		t.Errorf("link text without stars = %q; want GitHub", got)
	}
	if n := link.Count(`[data-github-stars]`); n != 0 {
		t.Errorf("link without stars shows %d counts", n)
	}

	linked.GitHubStars = 12_345
	link = parseRepoHome(t, linked).One(`a[data-testid="repo-github-link"]`)
	if got := link.One(`[data-github-stars="12345"]`).Text(); got != "12.3k" {
		t.Errorf("header star count = %q; want 12.3k", got)
	}
	if got := link.Attr("title"); got != "View on GitHub - 12,345 stars" {
		t.Errorf("header link title = %q", got)
	}
}
