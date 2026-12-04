//go:build integration

package integration_test

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestGitHubPRRequestedReviewers proves, through a running server and signed
// webhooks, that a GitHub user asked to review a PR finds it in their
// GitStack queue, and that it leaves the queue when GitHub drops the request
// (review_request_removed) or the reviewer submits a review on GitHub.
func TestGitHubPRRequestedReviewers(t *testing.T) {
	const (
		webhookSecret = "topsecret"
		ghOwner       = "octo"
		ghRepoName    = "gadgets"
		prNumber      = 21
		handle        = "prsync"
		reviewerID    = 4242
		reviewerLogin = "octo-rev"
	)

	srv := bootPRSyncServer(t, webhookSecret)
	ns := handle
	repoQual := ns + "/" + ghRepoName

	apiPostTo(t, srv, srv.token, "/repos", map[string]any{"namespace": ns, "name": ghRepoName}, nil)
	clone := t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+repoQual+".git", clone)
	mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", handle)
	writeFile(t, clone, "README.md", "# gadgets\n")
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

	// The repo owner signs in with GitHub in production; dev logins carry no
	// GitHub id, so link one the way the OAuth callback would.
	if _, err := openServerDB(t, filepath.Dir(srv.ghRoot)).Exec(
		`UPDATE users SET github_id = $1, github_login = $2 WHERE handle = $3`, reviewerID, reviewerLogin, handle,
	); err != nil {
		t.Fatalf("link github id: %v", err)
	}
	cookie := devLoginCookie(t, srv, handle)

	pr := prPayload{
		Number: prNumber, ID: 900000 + prNumber, Title: "Add a gadget", State: "open",
		HeadRef: "feature/gadget", HeadSHA: headSHA, HeadRepoFullName: ghOwner + "/" + ghRepoName,
		BaseRef: "main", BaseSHA: baseSHA, AuthorLogin: "octo-author",
		HTMLURL: prHTMLURL(ghOwner, ghRepoName, prNumber),
	}

	// Opened with no reviewers: not in the owner's queue as a requested review.
	postWebhook(t, srv, webhookSecret, "pull_request", prEventBody("opened", pr, repoID), http.StatusOK)
	reviewID := waitForReviewOnBranch(t, srv, repoQual, fmt.Sprintf("gh-pr/%d", prNumber))
	if q := navQueue(t, srv, cookie); strings.Contains(q, "Needs your review") {
		t.Fatalf("queue before any request already has a requested review:\n%s", q)
	}

	// review_requested: the PR's review is in the queue, from its GitHub author.
	pr.Reviewers = []prReviewerRef{{ID: reviewerID, Login: reviewerLogin}}
	postWebhook(t, srv, webhookSecret, "pull_request", prEventBody("review_requested", pr, repoID), http.StatusOK)
	q := navQueue(t, srv, cookie)
	assertContains(t, q, "Needs your review", "requested review missing from the queue")
	assertContains(t, q, reviewID, "queue does not name the PR's review")
	assertContains(t, q, "from octo-author on GitHub", "queue card does not name the PR's GitHub author")

	// review_request_removed: gone again.
	pr.Reviewers = nil
	postWebhook(t, srv, webhookSecret, "pull_request", prEventBody("review_request_removed", pr, repoID), http.StatusOK)
	if q := navQueue(t, srv, cookie); strings.Contains(q, "Needs your review") {
		t.Fatalf("queue still lists the review after review_request_removed:\n%s", q)
	}

	// Requested again, then the reviewer submits a review on GitHub: GitHub
	// drops them from requested_reviewers and sends only the review event.
	pr.Reviewers = []prReviewerRef{{ID: reviewerID, Login: reviewerLogin}}
	postWebhook(t, srv, webhookSecret, "pull_request", prEventBody("review_requested", pr, repoID), http.StatusOK)
	assertContains(t, navQueue(t, srv, cookie), "Needs your review", "re-requested review missing from the queue")
	submitted := mustJSON(map[string]any{
		"action": "submitted",
		"review": map[string]any{
			"id": 810001, "state": "approved", "body": "LGTM",
			"user":      map[string]any{"id": reviewerID, "login": reviewerLogin},
			"commit_id": headSHA, "submitted_at": "2024-01-20T12:30:00Z",
		},
		"pull_request": map[string]any{
			"number": prNumber, "updated_at": "2024-01-20T12:30:00Z",
			"requested_reviewers": []prReviewerRef{},
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	})
	postWebhook(t, srv, webhookSecret, "pull_request_review", submitted, http.StatusOK)
	if q := navQueue(t, srv, cookie); strings.Contains(q, "Needs your review") {
		t.Fatalf("queue still lists the review after the reviewer reviewed on GitHub:\n%s", q)
	}
}

// TestGitHubPRQueueSetting proves the "GitHub PRs stay in my queue" setting
// through a running server: a reviewer who requests changes on GitHub drops
// off GitHub's requested list, yet under the default (until I approve) the
// PR stays in their queue, including after the author replies. Saving
// "only while requested" on /settings (through the CSRF check) takes it out
// at once; "when the author responds" brings it back for the reply.
func TestGitHubPRQueueSetting(t *testing.T) {
	const (
		webhookSecret = "topsecret"
		ghOwner       = "octo"
		ghRepoName    = "widgets"
		prNumber      = 31
		handle        = "prsync"
		reviewerID    = 5151
		reviewerLogin = "octo-queue"
	)

	srv := bootPRSyncServer(t, webhookSecret)
	ns := handle
	repoQual := ns + "/" + ghRepoName

	apiPostTo(t, srv, srv.token, "/repos", map[string]any{"namespace": ns, "name": ghRepoName}, nil)
	clone := t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+repoQual+".git", clone)
	mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", handle)
	writeFile(t, clone, "README.md", "# widgets\n")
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

	if _, err := openServerDB(t, filepath.Dir(srv.ghRoot)).Exec(
		`UPDATE users SET github_id = $1, github_login = $2 WHERE handle = $3`, reviewerID, reviewerLogin, handle,
	); err != nil {
		t.Fatalf("link github id: %v", err)
	}
	cookie := devLoginCookie(t, srv, handle)

	pr := prPayload{
		Number: prNumber, ID: 900000 + prNumber, Title: "Add a widget", State: "open",
		HeadRef: "feature/widget", HeadSHA: headSHA, HeadRepoFullName: ghOwner + "/" + ghRepoName,
		BaseRef: "main", BaseSHA: baseSHA, AuthorLogin: "octo-author",
		HTMLURL:   prHTMLURL(ghOwner, ghRepoName, prNumber),
		Reviewers: []prReviewerRef{{ID: reviewerID, Login: reviewerLogin}},
	}
	postWebhook(t, srv, webhookSecret, "pull_request", prEventBody("opened", pr, repoID), http.StatusOK)
	reviewID := waitForReviewOnBranch(t, srv, repoQual, fmt.Sprintf("gh-pr/%d", prNumber))
	assertContains(t, navQueue(t, srv, cookie), reviewID, "requested review missing from the queue")

	// The reviewer requests changes on GitHub, which takes them off the
	// requested list.
	postWebhook(t, srv, webhookSecret, "pull_request_review", mustJSON(map[string]any{
		"action": "submitted",
		"review": map[string]any{
			"id": 820001, "state": "changes_requested", "body": "Needs a test.",
			"user":      map[string]any{"id": reviewerID, "login": reviewerLogin},
			"commit_id": headSHA, "submitted_at": "2024-01-20T12:30:00Z",
		},
		"pull_request": map[string]any{
			"number": prNumber, "updated_at": "2024-01-20T12:30:00Z",
			"requested_reviewers": []prReviewerRef{},
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	}), http.StatusOK)
	q := navQueue(t, srv, cookie)
	assertContains(t, q, reviewID, "until I approve: the PR left the queue after requesting changes")
	assertContains(t, q, "you requested changes", "until I approve: the card does not say why")

	// The author replies on the PR (after the review): still waiting on the
	// reviewer under the default.
	postWebhook(t, srv, webhookSecret, "issue_comment", mustJSON(map[string]any{
		"action": "created",
		"issue":  map[string]any{"number": prNumber, "pull_request": map[string]any{"url": "https://example/pr"}},
		"comment": map[string]any{
			"id": 830001, "body": "Added one, @" + reviewerLogin + ".",
			"user":       map[string]any{"id": 6161, "login": "octo-author"},
			"created_at": "2024-01-20T13:00:00Z", "updated_at": "2024-01-20T13:00:00Z",
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	}), http.StatusOK)
	q = navQueue(t, srv, cookie)
	assertContains(t, q, reviewID, "until I approve: the PR is not in the queue after the author replied")
	assertContains(t, q, "Needs your review", "until I approve: the PR is not under Needs your review")

	// The settings form refuses a POST without the page's CSRF token.
	csrf := settingsCSRF(t, srv, cookie)
	if status := postQueueSetting(t, srv, cookie, "", "while_requested"); status != http.StatusForbidden {
		t.Fatalf("queue setting without CSRF = %d; want 403", status)
	}
	assertContains(t, navQueue(t, srv, cookie), reviewID, "a refused setting change still moved the queue")

	// Only while requested: GitHub dropped the request, so it is gone.
	if status := postQueueSetting(t, srv, cookie, csrf, "while_requested"); status != http.StatusOK {
		t.Fatalf("save while_requested = %d", status)
	}
	if q := navQueue(t, srv, cookie); strings.Contains(q, reviewID) {
		t.Fatalf("only while requested: the PR is still in the queue:\n%s", q)
	}

	// When the author responds: the reply after the review brings it back.
	if status := postQueueSetting(t, srv, cookie, csrf, "author_responds"); status != http.StatusOK {
		t.Fatalf("save author_responds = %d", status)
	}
	q = navQueue(t, srv, cookie)
	assertContains(t, q, reviewID, "when the author responds: the replied-to PR is not in the queue")
	assertContains(t, q, "author replied", "when the author responds: the card does not say the author replied")
}

// settingsCSRF reads the CSRF token /settings hands the cookie's browser.
func settingsCSRF(t *testing.T, srv *prSyncServer, cookie string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.url+"/settings", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: cookie})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("settings page: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	m := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindSubmatch(body)
	if res.StatusCode != http.StatusOK || m == nil {
		t.Fatalf("settings page: status %d, no csrf meta", res.StatusCode)
	}
	return string(m[1])
}

// postQueueSetting saves the Queue setting the way the page's htmx form
// does, with csrf in X-CSRF-Token ("" sends none), and returns the status.
func postQueueSetting(t *testing.T, srv *prSyncServer, cookie, csrf, mode string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.url+"/settings/queue", strings.NewReader("mode="+mode))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: cookie})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("queue setting: %v", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

// navQueue fetches the top bar's queue popover body as the cookie's viewer.
// It always evaluates fresh (never the badge cache).
func navQueue(t *testing.T, srv *prSyncServer, cookie string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.url+"/-/nav/queue", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: cookie})
	req.Header.Set("HX-Request", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("nav queue: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("nav queue: status %d\n%s", res.StatusCode, body)
	}
	return string(body)
}
