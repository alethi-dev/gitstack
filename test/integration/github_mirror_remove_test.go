//go:build integration

package integration_test

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// apiRawTo sends method to srv's API and returns the status and body,
// whatever the status.
func apiRawTo(t *testing.T, srv *prSyncServer, method, token, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.apiURL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("api %s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

type mirrorRemoval struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details struct {
		GitHubManaged      []string `json:"github_managed"`
		PullRequestReviews []string `json:"pull_request_reviews"`
		GitHubOnlyChecks   []string `json:"github_only_checks"`
	} `json:"details"`
	Blocked          bool     `json:"blocked"`
	Removed          bool     `json:"removed"`
	GitHubOnlyChecks []string `json:"github_only_checks"`
}

func decodeRemoval(t *testing.T, body string) mirrorRemoval {
	t.Helper()
	var m mirrorRemoval
	var wrapped struct {
		Error *mirrorRemoval `json:"error"`
	}
	if json.Unmarshal([]byte(body), &wrapped) == nil && wrapped.Error != nil {
		return *wrapped.Error
	}
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return m
}

// An owner removes a repo's GitHub mirror: refused while the policy gives
// a branch to GitHub or a review made from a pull request is open, each
// named; done once they are gone, audited, with GitHub untouched; and the
// repo mirrors again afterwards.
func TestGitHubMirrorRemoval(t *testing.T) {
	const secret = "mirror-removal-secret"
	srv := bootPRSyncServer(t, secret)

	// github_managed refuses.
	managed := newARRepo(t, srv, secret, "rm-managed", "[mirror]\ngithub_managed = [\"deploy\", \"release/*\"]\n")
	status, body := apiRawTo(t, srv, http.MethodDelete, srv.token, "/repos/prsync/"+managed.name+"/mirror/github")
	m := decodeRemoval(t, body)
	if status != http.StatusConflict || m.Code != "mirror_removal_blocked" ||
		strings.Join(m.Details.GitHubManaged, ",") != "deploy,release/*" ||
		!strings.Contains(m.Message, "remove deploy, release/* from [mirror] github_managed") {
		t.Fatalf("removal with managed branches = %d %s", status, body)
	}

	// An open review made from a pull request refuses.
	// build runs on gha, a GitHub Actions builder, which needs the link.
	r := newARRepo(t, srv, secret, "rm-pr", starOf(`check("build", by = "gha")`))
	apiPostTo(t, srv, srv.token, "/repos/prsync/"+r.name+"/builders",
		map[string]any{"name": "gha", "kind": "github", "settings": map[string]string{"workflow": "ci.yml"}}, nil)
	base := strings.TrimSpace(mustRun(t, r.clone, "git", "rev-parse", "HEAD"))
	head := buildGitHubSidePRHead(t, filepath.Join(srv.ghRoot, "octo", r.name+".git"), r.clone, base, 5)
	postWebhook(t, srv, secret, "pull_request", prEventBody("opened", prPayload{
		Number: 5, ID: 905, Title: "From a fork", State: "open", HeadRef: "fork-change", HeadSHA: head,
		HeadRepoFullName: "octo/" + r.name, BaseRef: "main", BaseSHA: base, AuthorLogin: "octo-author",
		HTMLURL: prHTMLURL("octo", r.name, 5),
	}, r.repoID), http.StatusOK)
	prReview := waitForReviewOnBranch(t, srv, "prsync/"+r.name, "gh-pr/5")
	status, body = apiRawTo(t, srv, http.MethodGet, srv.token, "/repos/prsync/"+r.name+"/mirror/github/removal")
	if m := decodeRemoval(t, body); status != 200 || !m.Blocked || !strings.Contains(body, `"pull_request_reviews":["`+prReview+`"]`) {
		t.Fatalf("removal preview = %d %s", status, body)
	}
	status, body = apiRawTo(t, srv, http.MethodDelete, srv.token, "/repos/prsync/"+r.name+"/mirror/github")
	if m := decodeRemoval(t, body); status != http.StatusConflict || strings.Join(m.Details.PullRequestReviews, ",") != prReview ||
		!strings.Contains(m.Message, "merge or close the pull requests behind "+prReview+" on GitHub, or abandon them, first") {
		t.Fatalf("removal with an open pull request review = %d %s", status, body)
	}

	// Abandoned, nothing blocks: removed. The GitHub-only checks come from
	// the checks recent lands were held to, and nothing has landed here
	// (httpapi's TestPolicyStarLandedChecksSurfaces covers them).
	apiPostTo(t, srv, srv.token, "/repos/prsync/"+r.name+"/reviews/"+prReview+"/abandon", map[string]any{}, nil)
	status, body = apiRawTo(t, srv, http.MethodDelete, srv.token, "/repos/prsync/"+r.name+"/mirror/github")
	if m := decodeRemoval(t, body); status != 200 || !m.Removed || len(m.GitHubOnlyChecks) != 0 {
		t.Fatalf("removal = %d %s", status, body)
	}
	if out, _ := runGSHome(srv.home, r.clone, "repo", "mirror-status"); strings.Contains(out, "github.com/octo/"+r.name) {
		t.Fatalf("mirror-status still names the GitHub repository:\n%s", out)
	} else {
		t.Logf("mirror-status after removal:\n%s", out)
	}
	if got := strings.TrimSpace(mustRun(t, "", "git", "--git-dir", filepath.Join(srv.ghRoot, "octo", r.name+".git"), "rev-parse", "refs/heads/main")); got != base {
		t.Fatalf("GitHub's main = %s, want it untouched at %s", got, base)
	}
	status, body = apiRawTo(t, srv, http.MethodGet, srv.adminToken, "/admin/audit?action=repo.github_mirror.remove")
	if status != 200 || !strings.Contains(body, "repo.github_mirror.remove") || !strings.Contains(body, "prsync/"+r.name) {
		t.Fatalf("audit = %d %s", status, body)
	}
	if status, _ := apiRawTo(t, srv, http.MethodDelete, srv.token, "/repos/prsync/"+r.name+"/mirror/github"); status != http.StatusNotFound {
		t.Fatalf("a second removal = %d, want 404", status)
	}

	// The GitHub Actions builder reads broken now: nothing can dispatch
	// its workflow.
	status, body = apiRawTo(t, srv, http.MethodGet, srv.token, "/repos/prsync/"+r.name+"/builders")
	if status != 200 || !strings.Contains(body, "no longer linked to GitHub") {
		t.Fatalf("builders after removal = %d %s", status, body)
	}

	// The check on it fails closed: nothing is asked of the broken
	// builder, and a land that requires it is refused, not let through
	// with the gate off.
	mustRunHome(t, srv.home, r.clone, "git", "fetch", "-q", "origin")
	mustRunHome(t, srv.home, r.clone, "git", "checkout", "-q", "-b", "after", "origin/main")
	writeFile(t, r.clone, "after.txt", "after\n")
	r.gs("add", "after.txt")
	created := arCreated.FindStringSubmatch(r.gs("commit", "-m", "after the mirror", "--review", "-t", "after the mirror"))
	if created == nil {
		t.Fatal("gs commit --review printed no review id")
	}
	reviewID := created[1]
	if status, out := apiPostRawTo(t, srv, srv.token, "/repos/prsync/"+r.name+"/reviews/"+reviewID+"/land", map[string]any{}); status != http.StatusConflict ||
		!strings.Contains(out, "checks_missing") {
		t.Fatalf("land requiring the GitHub-only check after removal = %d %s", status, out)
	}

	// Mirroring again works like any repo with no link.
	out, err := runGSHome(srv.home, r.clone, "repo", "mirror-github", "--owner", "octo", "--name", r.name+"-again")
	if err != nil || !strings.Contains(out, "created github.com/octo/"+r.name+"-again") {
		t.Fatalf("mirror-github after removal: %v\n%s", err, out)
	}
}
