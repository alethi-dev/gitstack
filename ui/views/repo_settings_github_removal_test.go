package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
)

func TestRepoGitHubRemoval(t *testing.T) {
	render := func(m *RepoSettingsGitHubRemoval) htmltest.Node {
		t.Helper()
		var buf bytes.Buffer
		if err := repoGitHubRemoval("octo/api", m).Render(context.Background(), &buf); err != nil {
			t.Fatal(err)
		}
		return htmltest.Parse(t, buf.String())
	}

	// Blockers show before anyone presses Remove, and the button is off.
	doc := render(&RepoSettingsGitHubRemoval{Action: "/acme/api/settings/github/remove", PolicyURL: "/acme/api/blob/main/.gitstack/policy.toml",
		ManagedBranches:    []string{"deploy", "release/*"},
		PullRequestReviews: []RepoSettingsReviewLink{{ID: "R4", URL: "/acme/api/reviews/R4"}}})
	managed := doc.One(`[data-github-removal-blocker="managed"]`)
	if got := len(managed.All(`[data-github-removal-branch]`)); got != 2 || !strings.Contains(managed.Text(), "github_managed") {
		t.Errorf("managed blocker = %q", managed.Text())
	}
	prs := doc.One(`[data-github-removal-blocker="pull_requests"]`)
	if prs.One(`a[data-github-removal-review][href="/acme/api/reviews/R4"]`).Text() != "R4" || !strings.Contains(prs.Text(), "Merge or close each on GitHub, or abandon it, first.") {
		t.Errorf("pull request blocker = %q", prs.Text())
	}
	doc.One(`button[data-github-removal-open][disabled]`)
	doc.AssertNone(`[data-github-removal-confirm]`)

	// While GitHub refuses a rewritten history they block nothing, and are
	// still named.
	doc = render(&RepoSettingsGitHubRemoval{Action: "/x", Rewritten: true, ManagedBranches: []string{"deploy"}, PullRequestReviews: []RepoSettingsReviewLink{{ID: "R4", URL: "/r"}}})
	if got := doc.One(`[data-github-removal-blockers]`).Text(); strings.Count(got, "It stops following GitHub.") != 2 || strings.Contains(got, "first") {
		t.Errorf("with a rewrite: %q", got)
	}
	doc.AssertNone(`button[data-github-removal-open][disabled]`)
	doc.One(`[data-github-removal-confirm][hidden]`)

	// Nothing blocks: the confirm names the GitHub-only checks.
	doc = render(&RepoSettingsGitHubRemoval{Action: "/acme/api/settings/github/remove", GitHubOnlyChecks: []string{"build", "github:lint"}})
	doc.AssertNone(`[data-github-removal-blockers]`, `button[data-github-removal-open][disabled]`)
	confirm := doc.One(`[data-github-removal-confirm][hidden]`)
	if got := confirm.One(`[data-github-removal-checks]`).Text(); !strings.Contains(got, "build") || !strings.Contains(got, "github:lint") ||
		!strings.Contains(got, "are refused until the policy changes") {
		t.Errorf("confirm = %q", got)
	}
	confirm.One(`form[hx-post="/acme/api/settings/github/remove"] button[data-github-removal-submit]`)
}
