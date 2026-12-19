//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestGitHubPRDiscussionThroughGS proves, with the gs binary against a
// running server in local GitHub App mode, that the review of a pull
// request opened on GitHub carries the pull request's discussion both
// ways: gs review comments lists what was said on GitHub, and gs review
// comment, reply, approve and request-changes post to the pull request
// instead of storing comments of the review's own that GitHub never sees.
func TestGitHubPRDiscussionThroughGS(t *testing.T) {
	const (
		webhookSecret = "topsecret"
		ghOwner       = "octo"
		ghRepoName    = "talks"
		prNumber      = 44
		handle        = "prsync"
	)
	srv := bootPRSyncServer(t, webhookSecret)
	ns := handle
	repoQual := ns + "/" + ghRepoName

	apiPostTo(t, srv, srv.token, "/repos", map[string]any{"namespace": ns, "name": ghRepoName}, nil)
	clone := t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+repoQual+".git", clone)
	mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", handle)
	writeFile(t, clone, "README.md", "# talks\n")
	mustRun(t, clone, "git", "add", "README.md")
	mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, clone)
	baseSHA := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))

	repoID := localRepoIDLike(ghOwner, ghRepoName)
	setGitHubLink(t, srv, ns, ghRepoName, registry.GitHubLink{
		Owner: ghOwner, Repo: ghRepoName, RepoID: repoID, InstallationID: 1, MirrorEnabled: true,
	})
	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	headSHA := buildGitHubSidePRHead(t, ghBare, clone, baseSHA, prNumber)
	postWebhook(t, srv, webhookSecret, "pull_request", prEventBody("opened", prPayload{
		Number: prNumber, ID: 900000 + prNumber, Title: "Add a talk", State: "open",
		HeadRef: "feature/talk", HeadSHA: headSHA, HeadRepoFullName: ghOwner + "/" + ghRepoName,
		BaseRef: "main", BaseSHA: baseSHA, AuthorLogin: "octo-author",
		HTMLURL: prHTMLURL(ghOwner, ghRepoName, prNumber),
	}, repoID), http.StatusOK)
	reviewID := waitForReviewOnBranch(t, srv, repoQual, fmt.Sprintf("gh-pr/%d", prNumber))

	// What was said on GitHub: a conversation comment and an inline thread.
	postWebhook(t, srv, webhookSecret, "issue_comment",
		issueCommentBody("created", prNumber, 700001, "Greptile summary", "greptile-bot", repoID, true), http.StatusOK)
	postWebhook(t, srv, webhookSecret, "pull_request_review_comment", mustJSON(map[string]any{
		"action": "created",
		"comment": map[string]any{
			"id": 710001, "body": "P2: ignore build output", "path": "widget-44.txt", "line": 1, "side": "RIGHT",
			"commit_id": headSHA, "user": map[string]any{"login": "greptile-bot"},
			"created_at": "2024-01-20T11:05:00Z", "updated_at": "2024-01-20T11:05:00Z",
		},
		"pull_request": map[string]any{"number": prNumber},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	}), http.StatusOK)

	gs := func(args ...string) string {
		t.Helper()
		out, err := runGSHome(srv.home, "", append(args, "--repo", repoQual)...)
		if err != nil {
			t.Fatalf("gs %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}

	show := gs("review", "show", reviewID)
	assertContains(t, show, fmt.Sprintf("mirrors: GitHub pull request #%d", prNumber), "show does not name the pull request")
	comments := gs("review", "comments", reviewID)
	assertContains(t, comments, "gh-conv-700001", "GitHub conversation comment missing from gs review comments")
	assertContains(t, comments, "Greptile summary", "GitHub conversation comment body missing")
	assertContains(t, comments, "gh-rc-710001", "GitHub inline thread missing from gs review comments")
	assertContains(t, comments, "widget-44.txt:1", "GitHub inline thread has no place")

	// A comment from gs goes to the pull request and is listed with the rest.
	out := gs("review", "comment", reviewID, "-m", "From the command line")
	assertContains(t, out, fmt.Sprintf("commented on GitHub pull request #%d", prNumber), "comment did not go to GitHub")
	out = gs("review", "comment", reviewID, "--file", "widget-44.txt", "--line", "1", "-m", "Rename this")
	assertContains(t, out, fmt.Sprintf("commented inline on GitHub pull request #%d", prNumber), "line comment did not go inline")
	out = gs("review", "reply", reviewID, "gh-rc-710001", "-m", "Agreed")
	assertContains(t, out, "replied on gh-rc-710001 on GitHub", "reply did not go to GitHub")

	comments = gs("review", "comments", reviewID)
	for _, body := range []string{"From the command line", "Rename this", "Agreed"} {
		assertContains(t, comments, body, "gs review comments does not list what gs posted")
	}
	if regexp.MustCompile(`(?m)^[0-9A-Z]{4,}\t`).MatchString(comments) {
		t.Fatalf("a comment was stored on the review instead of GitHub:\n%s", comments)
	}

	if out, err := runGSHome(srv.home, "", "review", "resolve", reviewID, "gh-rc-710001", "--repo", repoQual); err == nil ||
		!strings.Contains(out, "resolve it there") {
		t.Fatalf("resolving a GitHub thread: err=%v\n%s", err, out)
	}

	out = gs("review", "request-changes", reviewID, "-m", "Handle the empty case")
	assertContains(t, out, "requested changes on "+reviewID, "request-changes did not go to GitHub")
	out = gs("review", "approve", reviewID)
	assertContains(t, out, fmt.Sprintf("approved %s (GitHub pull request #%d)", reviewID, prNumber), "approve did not go to GitHub")
	comments = gs("review", "comments", reviewID)
	assertContains(t, comments, "[changes requested] Handle the empty case", "the change request is not listed")
	assertContains(t, comments, "[approved]", "the approval is not listed")
}
