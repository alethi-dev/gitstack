//go:build integration

package integration_test

import (
	"net/url"
	"os/exec"
	"strings"
	"testing"
)

// reviewNeedsRebase reads a feat review's needs_rebase flag from the
// branch's review list (the single-review endpoint does not carry it).
func reviewNeedsRebase(t *testing.T, repo, reviewID string) bool {
	t.Helper()
	var out struct {
		Reviews []struct {
			ReviewID    string `json:"review_id"`
			NeedsRebase bool   `json:"needs_rebase"`
		} `json:"reviews"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews", url.Values{"branch": {"feat"}}, &out)
	for _, r := range out.Reviews {
		if r.ReviewID == reviewID {
			return r.NeedsRebase
		}
	}
	t.Fatalf("review %s not listed on feat", reviewID)
	return false
}

// landOnMainFromSecondClone is landOnMain from a fresh clone, for a test
// whose own clone holds another branch's stack in its manifest slot.
func landOnMainFromSecondClone(t *testing.T, repo, file string) string {
	t.Helper()
	other := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", serverURL+"/"+repo+".git", other).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	mustGitIn(t, other, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, other, "config", "user.name", "alice")
	return landOnMain(t, other, "mainwork", file)
}

// partialRebaseThenSync drives a server-side stack rebase whose bottom review
// (lower) rebases cleanly while the review above it (upper) conflicts, then
// the local recovery: gs sync must adopt the server's rebased lower review
// and replay the upper one onto it, pause on the conflict, and push after
// gs sync --continue. onto is the branch the stack is rebased onto.
func partialRebaseThenSync(t *testing.T, repo, clone, onto, lower, upper string) {
	t.Helper()
	out, err := runGS(clone, "review", "rebase", "--stack", "--onto", onto)
	if err == nil || !strings.Contains(out, "stopped at "+upper) {
		t.Fatalf("server rebase did not stop at %s: err=%v\n%s", upper, err, out)
	}
	r1Server := serverReviewTip(t, repo, lower)
	r1Patchsets := len(serverPatchsets(t, repo, lower))
	if !reviewNeedsRebase(t, repo, upper) {
		t.Fatalf("%s is not flagged needs_rebase after the conflicting server rebase\n%s", upper, out)
	}

	// gs sync --abort leaves the branch and the manifest as they were.
	tipBefore := revParse(t, clone, "refs/heads/feat")
	manifestBefore := manifestJSON(loadManifest(t, clone))
	out, err = runGS(clone, "sync")
	if err == nil || !strings.Contains(out, "gs sync --continue") {
		t.Fatalf("gs sync did not pause on %s's conflict: err=%v\n%s", upper, err, out)
	}
	mustGS(t, clone, "sync", "--abort")
	if got := revParse(t, clone, "refs/heads/feat"); got != tipBefore {
		t.Errorf("feat = %s after gs sync --abort, want %s", got, tipBefore)
	}
	if got := manifestJSON(loadManifest(t, clone)); got != manifestBefore {
		t.Errorf("manifest after gs sync --abort:\n%s\nwant:\n%s", got, manifestBefore)
	}

	out, err = runGS(clone, "sync")
	if err == nil || !strings.Contains(out, "gs sync --continue") {
		t.Fatalf("gs sync did not pause on %s's conflict again: err=%v\n%s", upper, err, out)
	}
	writeFile(t, clone, "shared.txt", "resolved\n")
	mustGS(t, clone, "add", "shared.txt")
	out = mustGS(t, clone, "sync", "--continue")

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("manifest rows = %s", manifestJSON(m))
	}
	tip := revParse(t, clone, "refs/heads/feat")
	if m.Reviews[0].TipSHA != r1Server {
		t.Errorf("R1 tip = %s, want the server's rebased tip %s\n%s", m.Reviews[0].TipSHA, r1Server, out)
	}
	if m.Reviews[1].TipSHA != tip || m.BranchTip != tip {
		t.Errorf("R2 tip %s / branch_tip %s, want the branch tip %s", m.Reviews[1].TipSHA, m.BranchTip, tip)
	}
	if parent := revParse(t, clone, tip+"^"); parent != r1Server {
		t.Errorf("R2's parent = %s, want R1's server tip %s", parent, r1Server)
	}
	if got := serverReviewTip(t, repo, upper); got != tip {
		t.Errorf("server R2 tip = %s, want the pushed %s", got, tip)
	}
	if got := serverReviewTip(t, repo, lower); got != r1Server {
		t.Errorf("server R1 tip moved to %s", got)
	}
	if n := len(serverPatchsets(t, repo, lower)); n != r1Patchsets {
		t.Errorf("R1 patchsets %d -> %d: the push re-recorded the server's own rebase", r1Patchsets, n)
	}
	if reviewNeedsRebase(t, repo, upper) {
		t.Errorf("%s still needs_rebase after the resolved push", upper)
	}
	if _, commits := serverReviewBase(t, repo, upper); len(commits) != 1 {
		t.Errorf("R2 commits = %v, want its one commit", commits)
	}
}

// buildSharedConflictStack builds feat off origin/main: the lower review
// adds a.txt, the upper one adds shared.txt with "r2".
func buildSharedConflictStack(t *testing.T, clone string) {
	t.Helper()
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat", "origin/main")
	commitNewFile(t, clone, "a.txt", "a\n", "lower adds a")
	commitNewFile(t, clone, "shared.txt", "r2\n", "upper adds shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "lower")
	reviewCreate(t, clone, "HEAD~1..HEAD", "upper")
}

// TestSyncAdoptsPartialServerRebaseOntoMovedMain: main moved with a change
// that conflicts with R2 but not R1; gs review rebase --stack --onto main
// rebases R1 on the server and stops at R2.
func TestSyncAdoptsPartialServerRebaseOntoMovedMain(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildSharedConflictStack(t, clone)                          // R1, R2
	mainTip := landOnMainFromSecondClone(t, repo, "shared.txt") // R3
	mustGitIn(t, clone, "fetch", "-q", "origin")

	partialRebaseThenSync(t, repo, clone, "main", "R1", "R2")
	if !isAncestorIn(clone, mainTip, "refs/heads/feat") {
		t.Error("feat is not on the moved main")
	}
}

// TestSyncAdoptsPartialRetarget: the same shape on a retarget from main to
// a release branch that conflicts with the upper review. Main moved after
// the release was cut, and none of main's commits may reach the release
// stack.
func TestSyncAdoptsPartialRetarget(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "release/1.x")
	commitNewFile(t, clone, "shared.txt", "release\n", "release adds shared")
	mustGS(t, clone, "push")
	relTip := revParse(t, clone, "HEAD")
	mainOnly := landOnMain(t, clone, "mainwork", "main-only.txt") // R1
	buildSharedConflictStack(t, clone)                            // R2, R3

	partialRebaseThenSync(t, repo, clone, "release/1.x", "R2", "R3")
	if !isAncestorIn(clone, relTip, "refs/heads/feat") {
		t.Error("feat is not on the release branch")
	}
	if isAncestorIn(clone, mainOnly, "refs/heads/feat") {
		t.Error("main's commit reached the release stack")
	}
	if n := strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--count", relTip+"..refs/heads/feat")); n != "2" {
		t.Errorf("feat has %s commits above the release tip, want the stack's 2\n%s", n, mustGitIn(t, clone, "log", "--format=%h %s", relTip+"..refs/heads/feat"))
	}
	if m := loadManifest(t, clone); m.Base != "release/1.x" {
		t.Errorf("manifest base = %q, want release/1.x", m.Base)
	}
}
