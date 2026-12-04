//go:build integration

package integration_test

import (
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

// TestReviewCILandsLowerReview drives on-demand CI end to end on a mirrored
// repo with required checks: gs submit of a lower review is refused with a
// pointer at gs review ci, which pushes that review's tip to the mirror as
// gitstack/ci/<id>; a new patchset retires that branch, a fresh request
// re-pushes it, the check webhook for that exact tip unblocks the land, and
// the land deletes the CI branch.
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
	writeFile(t, clone, ".gitstack/checks.toml", "enabled = true\nrequired = [\"build\"]\n")
	mustRun(t, clone, "git", "add", "README.md", ".gitstack/checks.toml")
	mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, clone)
	baseSHA := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))

	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	if err := os.MkdirAll(filepath.Dir(ghBare), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "", "git", "init", "-q", "--bare", ghBare)
	mustRun(t, "", "git", "--git-dir", ghBare, "fetch", "-q", clone, baseSHA)
	mustRun(t, "", "git", "--git-dir", ghBare, "update-ref", "refs/heads/main", baseSHA)
	setGitHubLink(t, srv, ns, ghRepoName, registry.GitHubLink{
		Owner: ghOwner, Repo: ghRepoName, RepoID: repoID, InstallationID: 1, MirrorEnabled: true,
	})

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

	// A two-review stack; only its top is the branch head CI runs on.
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

	// Landing only the lower review is refused, pointing at gs review ci.
	out, err := runGSHome(srv.home, clone, "submit", lower)
	if err == nil {
		t.Fatalf("gs submit %s landed an untested boundary:\n%s", lower, out)
	}
	if !strings.Contains(out, "next: gs review ci "+lower+", then gs submit "+lower+" once checks pass") {
		t.Fatalf("checks_missing refusal does not point at gs review ci:\n%s", out)
	}

	ciRef := "refs/heads/gitstack/ci/" + lower
	out = gs("review", "ci", lower)
	if !strings.Contains(out, "CI requested for "+lower) || !strings.Contains(out, "gitstack/ci/"+lower) {
		t.Fatalf("gs review ci output:\n%s", out)
	}
	lowerTip := reviewTip(t, clone, lower)
	waitForCondition(t, 20*time.Second, "CI branch mirrored", func() bool { return ghRef(ciRef) == lowerTip })
	if out = gs("review", "ci", lower); !strings.Contains(out, "CI already requested for "+lower) {
		t.Fatalf("repeat gs review ci output:\n%s", out)
	}
	// The CI branch never becomes a forge branch.
	if heads := mustRunHome(t, srv.home, clone, "git", "ls-remote", "origin", "refs/heads/gitstack/*"); strings.TrimSpace(heads) != "" {
		t.Fatalf("forge advertises a CI branch:\n%s", heads)
	}

	// A new patchset on the lower review retires its CI branch.
	gs("checkout", lower)
	writeFile(t, clone, "a.txt", "a, revised\n")
	gs("add", "a.txt")
	gs("amend", "-m", "add a (revised)")
	gs("push")
	gs("top")
	waitForCondition(t, 20*time.Second, "stale CI branch deleted", func() bool { return ghRef(ciRef) == "" })

	// Ask again for the new tip, report its check, and land through it.
	gs("review", "ci", lower)
	lowerTip = reviewTip(t, clone, lower)
	waitForCondition(t, 20*time.Second, "CI branch re-pushed", func() bool { return ghRef(ciRef) == lowerTip })
	postWebhook(t, srv, secret, "check_run", checkRunBody("build", lowerTip, "gitstack/ci/"+lower, "completed", "success", repoID), http.StatusOK)
	out = gs("submit", lower)
	if !strings.Contains(out, "submitted "+lower) {
		t.Fatalf("gs submit %s after CI passed:\n%s", lower, out)
	}
	waitForCondition(t, 20*time.Second, "landed review's CI branch deleted", func() bool { return ghRef(ciRef) == "" })
}
