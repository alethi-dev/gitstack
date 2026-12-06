//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestReviewCILandsLowerReview drives a GitHub Actions builder end to end
// on a mirrored repo: gs submit of a lower review raises the ready line to
// it, and the planner asks the builder for its check on that review's own
// tip. The request runs on its own branch on the mirror,
// gitstack/ci/<request id>, which holds exactly that tip before the
// workflow is dispatched there. The run's check on that branch passes the
// request and unblocks the land, and the branch is deleted once the
// request has its answer.
func TestReviewCILandsLowerReview(t *testing.T) {
	const (
		ghOwner    = "octo"
		ghRepoName = "cirun"
		handle     = "prsync" // bootPRSyncServer mints this user
		secret     = "review-ci-secret"
	)
	srv := bootPRSyncServer(t, secret)
	ns := handle
	repoQual := ns + "/" + ghRepoName
	repoID := localRepoIDLike(ghOwner, ghRepoName)

	apiPostTo(t, srv, srv.token, "/repos",
		map[string]any{"namespace": ns, "name": ghRepoName}, nil)
	clone := t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+repoQual+".git", clone)
	mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", handle)
	writeFile(t, clone, "README.md", "# cirun\n")
	writeFile(t, clone, ".gitstack/policy.star", starOf(`check("build")`))
	mustRun(t, clone, "git", "add", "README.md", ".gitstack/policy.star")
	mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, clone)
	baseSHA := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))

	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	actions := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".actions")
	if err := os.MkdirAll(actions, 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "", "git", "init", "-q", "--bare", ghBare)
	mustRun(t, "", "git", "--git-dir", ghBare, "fetch", "-q", clone, baseSHA)
	mustRun(t, "", "git", "--git-dir", ghBare, "update-ref", "refs/heads/main", baseSHA)
	setGitHubLink(t, srv, ns, ghRepoName, registry.GitHubLink{
		Owner: ghOwner, Repo: ghRepoName, RepoID: repoID, InstallationID: 1, MirrorEnabled: true,
	})
	apiPostTo(t, srv, srv.token, repoBase(repoQual)+"/builders",
		map[string]any{"name": "gha", "kind": "github", "settings": map[string]string{"workflow": "ci.yml"}}, nil)

	gs := func(args ...string) string {
		t.Helper()
		out, err := runGSHome(srv.home, clone, args...)
		if err != nil {
			t.Fatalf("gs %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	ghRef := func(ref string) string {
		out, err := exec.Command("git", "--git-dir", ghBare, "rev-parse", "--verify", "--quiet", ref).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	created := regexp.MustCompile(`created (R\d+)`)
	createReview := func(rng, title string) string {
		t.Helper()
		m := created.FindStringSubmatch(gs("review", "create", rng, "-t", title))
		if m == nil {
			t.Fatalf("gs review create %s printed no review id", rng)
		}
		return m[1]
	}

	// A two-review stack.
	mustRunHome(t, srv.home, clone, "git", "checkout", "-q", "-b", "feat")
	writeFile(t, clone, "a.txt", "a\n")
	gs("add", "a.txt")
	gs("commit", "-m", "add a")
	writeFile(t, clone, "b.txt", "b\n")
	gs("add", "b.txt")
	gs("commit", "-m", "add b")
	gs("push")
	lower := createReview("HEAD~2..HEAD~1", "review-ci: lower")
	createReview("HEAD~1..HEAD", "review-ci: upper")
	head := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))
	waitForCondition(t, 20*time.Second, "feat mirrored", func() bool { return ghRef("refs/heads/feat") == head })
	lowerTip := reviewTip(t, clone, lower)

	// Landing only the lower review asks for its check first.
	if status, out := apiPostRawTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+lower+"/land", map[string]any{}); status != http.StatusConflict ||
		(!strings.Contains(out, "checks_started") && !strings.Contains(out, "checks_pending")) {
		t.Fatalf("land %s before its check ran = %d %s; want it to ask for the check", lower, status, out)
	}
	dispatched := regexp.MustCompile(`ci\.yml gitstack/ci/(\S+)`)
	var request string
	waitForCondition(t, 30*time.Second, "the workflow dispatched", func() bool {
		b, _ := os.ReadFile(filepath.Join(actions, "dispatches"))
		if m := dispatched.FindSubmatch(b); m != nil {
			request = string(m[1])
		}
		return request != ""
	})
	ciRef := "refs/heads/gitstack/ci/" + request
	if got := ghRef(ciRef); got != lowerTip {
		t.Fatalf("GitHub's %s = %q; want the lower review's tip %s (feat's head is %s)", ciRef, got, lowerTip, head)
	}
	if got := ghRef("refs/heads/feat"); got != head {
		t.Fatalf("feat on GitHub = %q; the request moved it", got)
	}
	// The CI branch never becomes a forge branch.
	if heads := mustRunHome(t, srv.home, clone, "git", "ls-remote", "origin", "refs/heads/gitstack/*"); strings.TrimSpace(heads) != "" {
		t.Fatalf("forge advertises a CI branch:\n%s", heads)
	}

	// The run on the request's branch reports, and the land goes through.
	run := fmt.Sprintf(`[{"id":1,"name":"ci","path":".github/workflows/ci.yml","event":"workflow_dispatch","status":"completed",`+
		`"conclusion":"success","head_branch":"gitstack/ci/%s","head_sha":%q,"display_title":"gitstack %s","check_suite_id":555000,"head_repository":{"id":%d},"repository":{"id":%d}}]`, request, lowerTip, request, repoID, repoID)
	if err := os.WriteFile(filepath.Join(actions, "runs-"+lowerTip+".json"), []byte(run), 0o644); err != nil {
		t.Fatal(err)
	}
	postWebhook(t, srv, secret, "check_run", mustJSON(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": 555001, "name": "build", "head_sha": lowerTip, "status": "completed", "conclusion": "success",
			"completed_at": "2024-01-20T12:05:00Z", "app": map[string]any{"slug": "github-actions"},
			"check_suite": map[string]any{"id": 555000, "head_branch": "gitstack/ci/" + request, "pull_requests": []any{}},
		},
		"repository":   map[string]any{"id": repoID},
		"installation": map[string]any{"id": 1},
	}), http.StatusOK)
	if status, out := apiPostRawTo(t, srv, srv.token, repoBase(repoQual)+"/reviews/"+lower+"/land", map[string]any{}); status != http.StatusOK {
		t.Fatalf("land %s after its check passed = %d %s", lower, status, out)
	}
	waitForCondition(t, 20*time.Second, "the request's branch deleted", func() bool { return ghRef(ciRef) == "" })
	// The land's own mirror pushes settle before the test's GitHub goes.
	landed := strings.Fields(mustRunHome(t, srv.home, clone, "git", "ls-remote", "origin", "refs/heads/main"))[0]
	waitForCondition(t, 20*time.Second, "main mirrored", func() bool { return ghRef("refs/heads/main") == landed })
	waitForCondition(t, 20*time.Second, "feat mirrored", func() bool {
		tip := strings.Fields(mustRunHome(t, srv.home, clone, "git", "ls-remote", "origin", "refs/heads/feat") + " -")[0]
		return ghRef("refs/heads/feat") == strings.TrimSuffix(tip, "-")
	})
	time.Sleep(time.Second)
}
