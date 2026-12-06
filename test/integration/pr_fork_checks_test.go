//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A pull request from a fork is held like a contributor's lane: the
// planner asks a builder for nothing on it until a maintainer approves CI
// on its tip, and then the builder's result on that request is what its
// checks read. A pull request from the repo itself is planned like any
// ready review, with no approval.
func TestForkPullRequestChecksNeedApproval(t *testing.T) {
	const (
		secret     = "forksecret"
		ghOwner    = "octo"
		ghRepoName = "gadgets"
	)
	var mu sync.Mutex
	var deliveries []plannerDelivery
	builder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d plannerDelivery
		_ = json.Unmarshal(b, &d)
		mu.Lock()
		deliveries = append(deliveries, d)
		mu.Unlock()
		w.WriteHeader(202)
	}))
	t.Cleanup(builder.Close)
	srv := bootPRSyncServer(t, secret)
	ns := "prsync"
	repoQual := ns + "/" + ghRepoName
	apiPostTo(t, srv, srv.token, "/repos", map[string]any{"namespace": ns, "name": ghRepoName}, nil)

	clone := t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+repoQual+".git", clone)
	mustRun(t, clone, "git", "config", "user.email", "prsync@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", "prsync")
	writeFile(t, clone, "README.md", "# gadgets\n")
	writeFile(t, clone, ".gitstack/policy.star", starOf(`check("test")`))
	mustRun(t, clone, "git", "add", "README.md", ".gitstack/policy.star")
	mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, clone)
	baseSHA := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))
	repoID := localRepoIDLike(ghOwner, ghRepoName)
	setGitHubLink(t, srv, ns, ghRepoName, registry.GitHubLink{Owner: ghOwner, Repo: ghRepoName, RepoID: repoID, InstallationID: 1})
	var conn struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/integrations",
		map[string]any{"kind": "webhook", "settings": map[string]string{"url": builder.URL + "/build"}}, &conn)

	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	open := func(number int, headRepo string) (reviewID, tip string) {
		t.Helper()
		head := buildGitHubSidePRHead(t, ghBare, clone, baseSHA, number)
		postWebhook(t, srv, secret, "pull_request", prEventBody("opened", prPayload{
			Number: number, ID: int64(910000 + number), Title: fmt.Sprintf("PR %d", number), State: "open",
			HeadRef: "feature", HeadSHA: head, HeadRepoFullName: headRepo, BaseRef: "main", BaseSHA: baseSHA,
			AuthorLogin: "someone", HTMLURL: prHTMLURL(ghOwner, ghRepoName, number),
		}, repoID), http.StatusOK)
		reviewID = waitForReviewOnBranch(t, srv, repoQual, fmt.Sprintf("gh-pr/%d", number))
		var agg struct {
			Patchsets []struct {
				TipSHA string `json:"tip_sha"`
			} `json:"patchsets"`
		}
		apiGetTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID, &agg)
		if len(agg.Patchsets) == 0 {
			t.Fatalf("review %s has no patchset", reviewID)
		}
		return reviewID, agg.Patchsets[len(agg.Patchsets)-1].TipSHA
	}

	// From a fork: nothing until a maintainer approves.
	forkID, forkTip := open(21, "eve/"+ghRepoName)
	time.Sleep(4 * time.Second) // a pass of the policy-eval job
	mu.Lock()
	if len(deliveries) != 0 {
		mu.Unlock()
		t.Fatalf("an unapproved fork pull request asked for %+v", deliveries)
	}
	mu.Unlock()
	var approved map[string]any
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+forkID+"/ci", map[string]any{"tip_sha": forkTip}, &approved)
	if approved["checks_started"] != true {
		t.Fatalf("approve = %v; want checks_started", approved)
	}
	first := waitDeliveries(t, &mu, &deliveries, 1)[0]
	if first.Event != "checks" || first.Target.SHA != forkTip || first.Target.Stack != "gh-pr/21" ||
		len(first.Checks) != 1 || first.Checks[0].Name != "test" {
		t.Fatalf("approval asked for %+v; want test on the fork's tip", first)
	}
	checksState := func(reviewID string) string {
		t.Helper()
		var agg struct {
			Checks struct {
				State string `json:"state"`
			} `json:"checks"`
		}
		apiGetTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+reviewID, &agg)
		return agg.Checks.State
	}
	if got := checksState(forkID); got != "pending" {
		t.Fatalf("checks before the result = %q; want pending", got)
	}
	if status, out := apiPostRawTo(t, srv, conn.FetchToken, "/repos/"+repoQual+"/commits/"+forkTip+"/checks",
		map[string]string{"request": first.Request, "name": "test", "outcome": "pass"}); status != 201 {
		t.Fatalf("pass = %d %s", status, out)
	}
	if got := checksState(forkID); got != "success" {
		t.Fatalf("checks after the builder's pass = %q; want success", got)
	}

	// From the repo itself: asked for with no approval.
	_, ownTip := open(22, ghOwner+"/"+ghRepoName)
	second := waitDeliveries(t, &mu, &deliveries, 2)[1]
	if second.Event != "checks" || second.Target.SHA != ownTip || second.Target.Stack != "gh-pr/22" {
		t.Fatalf("the repo's own pull request asked for %+v; want test on its tip", second)
	}
}
