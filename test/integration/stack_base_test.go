//go:build integration

package integration_test

import (
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// serverReviewBase reads a review's stored base branch and its latest
// patchset's commits.
func serverReviewBase(t *testing.T, repo, reviewID string) (base string, commits []string) {
	t.Helper()
	var out struct {
		BaseBranch string `json:"base_branch"`
		Patchsets  []struct {
			CommitSHAs []string `json:"commit_shas"`
		} `json:"patchsets"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	if len(out.Patchsets) == 0 {
		t.Fatalf("server review %s has no patchsets", reviewID)
	}
	return out.BaseBranch, out.Patchsets[len(out.Patchsets)-1].CommitSHAs
}

// serverManifest reads the branch manifest the server stores (the pushed
// blob at refs/gitstack/branches/<branch>/manifest), not the API's view.
func serverManifest(t *testing.T, repo, branch string) *manifest.Manifest {
	t.Helper()
	bare := suiteBare(t, repo)
	out, err := exec.Command("git", "--git-dir", bare, "cat-file", "-p", "refs/gitstack/branches/"+branch+"/manifest").Output()
	if err != nil {
		t.Fatalf("read server manifest for %s: %v", branch, err)
	}
	m, err := manifest.UnmarshalBlob(out)
	if err != nil {
		t.Fatalf("parse server manifest: %v", err)
	}
	return m
}

var createdRe = regexp.MustCompile(`created (R[0-9]+)`)

// landOnMain lands one commit adding file into main through a throwaway
// review branch (main refuses direct pushes) and returns the landed commit.
// It leaves the clone on main at the new tip.
func landOnMain(t *testing.T, clone, branch, file string) string {
	t.Helper()
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mustGitIn(t, clone, "checkout", "-q", "-b", branch, "origin/main")
	commitNewFile(t, clone, file, file+"\n", "main-only "+file)
	mustGS(t, clone, "push")
	out := mustGS(t, clone, "review", "create", "-t", "main-only "+file)
	m := createdRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no review id in: %s", out)
	}
	if out, err := runGS(clone, "submit", m[1], "--squash"); err != nil {
		t.Fatalf("submit %s: %v\n%s", m[1], err, out)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mustGitIn(t, clone, "checkout", "-q", "--detach", "origin/main")
	return remoteBranchTip(t, clone, "main")
}

func isAncestorIn(clone, a, b string) bool {
	return exec.Command("git", "-C", clone, "merge-base", "--is-ancestor", a, b).Run() == nil
}

// TestStackLandsIntoNonDefaultBase drives a stack that targets a release
// branch end to end: the first review names the base with --base, the second
// inherits it, the bottom review's slice holds only its own commit (not the
// release-only commits main lacks), landing it moves release/1.x and leaves
// main alone, and the review left behind is restacked onto release/1.x, by
// the server and by the sync gs submit runs, never onto main (which has a
// commit the release branch lacks, so a restack onto it would show).
func TestStackLandsIntoNonDefaultBase(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)

	mustGitIn(t, clone, "checkout", "-q", "-b", "release/1.x")
	commitNewFile(t, clone, "rel.txt", "rel\n", "release-only fix")
	mustGS(t, clone, "push")
	relBefore := revParse(t, clone, "HEAD")
	mainOnly := landOnMain(t, clone, "mainwork", "main-only.txt") // R1
	mainBefore := mainOnly

	mustGitIn(t, clone, "checkout", "-q", "-b", "feat", "release/1.x")
	commitNewFile(t, clone, "r1.txt", "r1\n", "R2 commit")
	commitNewFile(t, clone, "r2.txt", "r2\n", "R3 commit")
	r2Commit := revParse(t, clone, "HEAD~1")
	mustGS(t, clone, "push")
	out := mustGS(t, clone, "review", "create", "HEAD~2..HEAD~1", "-t", "R2", "--base", "release/1.x")
	if !strings.Contains(out, "lands into release/1.x") {
		t.Errorf("first create does not name the base:\n%s", out)
	}
	reviewCreate(t, clone, "HEAD~1..HEAD", "R3")

	if m := loadManifest(t, clone); m.Base != "release/1.x" {
		t.Fatalf("local manifest base = %q, want release/1.x", m.Base)
	}
	if m := serverManifest(t, repo, "feat"); m.Base != "release/1.x" {
		t.Errorf("server manifest base = %q, want release/1.x", m.Base)
	}
	for _, id := range []string{"R2", "R3"} {
		if base, _ := serverReviewBase(t, repo, id); base != "release/1.x" {
			t.Errorf("%s base = %q, want release/1.x", id, base)
		}
	}
	if _, commits := serverReviewBase(t, repo, "R2"); !slices.Equal(commits, []string{r2Commit}) {
		t.Errorf("R2 commits = %v, want only %s (the release-only commit is not R2's)", commits, r2Commit)
	}
	if out := mustGS(t, clone, "stack"); !strings.Contains(out, "lands into release/1.x") {
		t.Errorf("gs stack does not show the base:\n%s", out)
	}

	// --base on a branch that already has reviews is refused.
	if out, err := runGS(clone, "review", "create", "--base", "main", "-t", "nope"); err == nil ||
		!strings.Contains(out, "gs review rebase --stack --onto main") {
		t.Errorf("--base on an existing stack: err=%v\n%s", err, out)
	}

	if out, err := runGS(clone, "submit", "R2", "--squash"); err != nil {
		t.Fatalf("submit R2: %v\n%s", err, out)
	} else if !strings.Contains(out, "release/1.x") || strings.Contains(out, "onto main") {
		t.Errorf("submit output does not name release/1.x, or restacked onto main:\n%s", out)
	}

	if got := remoteBranchTip(t, clone, "main"); got != mainBefore {
		t.Errorf("main moved: %s -> %s", mainBefore, got)
	}
	relAfter := remoteBranchTip(t, clone, "release/1.x")
	if relAfter == relBefore {
		t.Fatal("release/1.x did not move; R2 did not land into it")
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if parent := revParse(t, clone, relAfter+"^"); parent != relBefore {
		t.Errorf("landed commit's parent = %s, want the old release tip %s", parent, relBefore)
	}

	r3Tip := serverReviewTip(t, repo, "R3")
	if parent := revParse(t, clone, r3Tip+"^"); parent != relAfter {
		t.Errorf("R3 parent = %s, want the new release tip %s", parent, relAfter)
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != r3Tip {
		t.Errorf("local feat = %s after submit, want R3's restacked tip %s", got, r3Tip)
	}
	out = mustGS(t, clone, "sync")
	if strings.Contains(out, "onto main") {
		t.Errorf("gs sync restacked onto main:\n%s", out)
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != r3Tip {
		t.Errorf("local feat = %s after sync, want %s", got, r3Tip)
	}
	if isAncestorIn(clone, mainOnly, "refs/heads/feat") {
		t.Error("feat picked up main's commit")
	}
	if m := loadManifest(t, clone); m.Base != "release/1.x" {
		t.Errorf("manifest base after land = %q, want release/1.x", m.Base)
	}
}

// TestRebaseStackOntoBranchRetargets moves a stack from main to a release
// branch with gs review rebase --stack --onto: every review takes the new
// base, the server manifest names it, the bottom review sits on the release
// tip, and a plain --onto <branch> without --stack is refused.
func TestRebaseStackOntoBranchRetargets(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "release/2.x")
	commitNewFile(t, clone, "rel.txt", "rel\n", "release-only fix")
	mustGS(t, clone, "push")
	relTip := revParse(t, clone, "HEAD")
	mustGitIn(t, clone, "checkout", "-q", "main")
	buildNReviewStack(t, clone, 2)

	if out, err := runGS(clone, "review", "rebase", "R1", "--onto", "release/2.x"); err == nil ||
		!strings.Contains(out, "--stack") {
		t.Errorf("rebase --onto <branch> without --stack: err=%v\n%s", err, out)
	}
	out := mustGS(t, clone, "review", "rebase", "--stack", "--onto", "release/2.x")
	if !strings.Contains(out, "stack now lands into release/2.x") {
		t.Errorf("rebase output:\n%s", out)
	}
	for _, id := range []string{"R1", "R2"} {
		if base, _ := serverReviewBase(t, repo, id); base != "release/2.x" {
			t.Errorf("%s base = %q, want release/2.x", id, base)
		}
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if parent := revParse(t, clone, serverReviewTip(t, repo, "R1")+"^"); parent != relTip {
		t.Errorf("R1 parent = %s, want the release tip %s", parent, relTip)
	}
	if m := serverManifest(t, repo, "feat"); m.Base != "release/2.x" {
		t.Errorf("server manifest base = %q, want release/2.x", m.Base)
	}
	mustGS(t, clone, "sync")
	if m := loadManifest(t, clone); m.Base != "release/2.x" {
		t.Errorf("manifest base after retarget = %q, want release/2.x", m.Base)
	}
	if got := revParse(t, clone, "refs/heads/feat"); got != serverReviewTip(t, repo, "R2") {
		t.Errorf("local feat %s is not the retargeted R2 tip", got)
	}
}

// TestRetargetConflictSyncKeepsTrunkOut retargets a main-based stack to a
// release branch it conflicts with. The server records the new base and
// flags the bottom review; gs sync then replays only the stack's own commits
// onto the release branch (main moved on after the release was cut, and none
// of main's commits may follow), pauses on the conflict, and pushes after
// gs sync --continue.
func TestRetargetConflictSyncKeepsTrunkOut(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "release/3.x")
	commitNewFile(t, clone, "conflict.txt", "release\n", "release edits conflict.txt")
	mustGS(t, clone, "push")
	relTip := revParse(t, clone, "HEAD")
	mainOnly := landOnMain(t, clone, "mainwork", "main-only.txt") // R1

	mustGitIn(t, clone, "checkout", "-q", "-b", "feat", "origin/main")
	commitNewFile(t, clone, "conflict.txt", "feat\n", "R2 edits conflict.txt")
	commitNewFile(t, clone, "r3.txt", "r3\n", "R3 commit")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "R2")
	reviewCreate(t, clone, "HEAD~1..HEAD", "R3")

	out, err := runGS(clone, "review", "rebase", "--stack", "--onto", "release/3.x")
	if err == nil {
		t.Fatalf("retarget onto a conflicting base succeeded:\n%s", out)
	}
	if !strings.Contains(out, "stack now lands into release/3.x") {
		t.Errorf("conflicting retarget does not confirm the recorded base:\n%s", out)
	}
	if base, _ := serverReviewBase(t, repo, "R2"); base != "release/3.x" {
		t.Errorf("R2 base after the conflicting retarget = %q, want release/3.x", base)
	}

	out, err = runGS(clone, "sync")
	if err == nil || !strings.Contains(out, "gs sync --continue") {
		t.Fatalf("gs sync did not pause on the conflict: err=%v\n%s", err, out)
	}
	// The paused sync left HEAD detached; gs status still prints its banner.
	if st := mustGS(t, clone, "status"); !strings.Contains(st, "! sync in progress") || !strings.Contains(st, "next: gs sync --continue") || !strings.Contains(st, "on feat") {
		t.Errorf("gs status during the paused sync:\n%s", st)
	}
	writeFile(t, clone, "conflict.txt", "resolved\n")
	mustGS(t, clone, "add", "conflict.txt")
	mustGS(t, clone, "sync", "--continue")

	if !isAncestorIn(clone, relTip, "refs/heads/feat") {
		t.Error("feat is not on the release branch")
	}
	if isAncestorIn(clone, mainOnly, "refs/heads/feat") {
		t.Error("the restack carried main's commit onto the release branch")
	}
	if n := strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--count", relTip+"..refs/heads/feat")); n != "2" {
		t.Errorf("feat has %s commits above the release tip, want the stack's 2", n)
	}
	_, commits := serverReviewBase(t, repo, "R2")
	if len(commits) != 1 || slices.Contains(commits, mainOnly) {
		t.Errorf("R2 commits = %v, want only its own commit (main's %s must not be there)", commits, mainOnly)
	}
}

// TestRetargetCleanSyncAdoptsServerTips retargets a stack built on main after
// main moved past the release cut, so the branch carries a main-only commit
// the release branch lacks. The server rebases the stack cleanly; gs sync must
// then adopt the server's tips (the main-only commit is on origin/main, so
// dropping it from the branch loses nothing), gs submit --stack lands into the
// release branch and resets the local branch, and plain gs cleanup deletes it.
func TestRetargetCleanSyncAdoptsServerTips(t *testing.T) {
	t.Parallel()
	repo, clone := retargetedMainStack(t, "release/5.x")

	if out, err := runGS(clone, "sync"); err != nil {
		t.Fatalf("gs sync after a clean retarget: %v\n%s", err, out)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	relTip := remoteBranchTip(t, clone, "release/5.x")
	if got := revParse(t, clone, "refs/heads/retarget-me~2"); got != relTip {
		t.Errorf("retarget-me~2 = %s, want the release tip %s", got, relTip)
	}
	if got, want := revParse(t, clone, "refs/heads/retarget-me"), serverReviewTip(t, repo, "R3"); got != want {
		t.Errorf("local retarget-me = %s, want the server's R3 tip %s", got, want)
	}
	if isAncestorIn(clone, revParse(t, clone, "refs/remotes/origin/main"), "refs/heads/retarget-me") {
		t.Error("retarget-me still carries main's commit")
	}
	landRetargetedAndCleanup(t, clone, "release/5.x")
}

// TestRetargetLandWithoutSyncResetsAndCleansUp is the same retarget with no
// gs sync before the land: the local branch still sits on main, under the
// main-only commit. The land's reset and gs cleanup judge only the stack's
// own commits against the release branch, so both still go through.
func TestRetargetLandWithoutSyncResetsAndCleansUp(t *testing.T) {
	t.Parallel()
	_, clone := retargetedMainStack(t, "release/6.x")
	landRetargetedAndCleanup(t, clone, "release/6.x")
}

// retargetedMainStack builds a two-review stack (R2, R3) on branch
// retarget-me off main after main moved past the cut of release (main gained
// MAIN_ONLY.md through R1), then retargets it onto release with
// gs review rebase --stack --onto, which the server does cleanly.
func retargetedMainStack(t *testing.T, release string) (repo, clone string) {
	t.Helper()
	repo, clone = newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", release)
	commitNewFile(t, clone, "rel.txt", "rel\n", "release-only fix")
	mustGS(t, clone, "push")
	landOnMain(t, clone, "mainwork", "MAIN_ONLY.md") // R1

	mustGitIn(t, clone, "checkout", "-q", "-b", "retarget-me", "origin/main")
	commitNewFile(t, clone, "one.txt", "one\n", "rt: one")
	commitNewFile(t, clone, "two.txt", "two\n", "rt: two")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "rt: one") // R2
	reviewCreate(t, clone, "HEAD~1..HEAD", "rt: two")   // R3

	out := mustGS(t, clone, "review", "rebase", "--stack", "--onto", release)
	if !strings.Contains(out, "stack now lands into "+release) {
		t.Fatalf("retarget output:\n%s", out)
	}
	return repo, clone
}

// landRetargetedAndCleanup lands the retargeted stack on retarget-me with
// gs submit --stack and checks it lands into release only, the local branch
// is reset to the new release tip, and plain gs cleanup deletes the branch
// locally and remotely and returns to main.
func landRetargetedAndCleanup(t *testing.T, clone, release string) {
	t.Helper()
	mustGitIn(t, clone, "fetch", "-q", "origin")
	mainBefore := remoteBranchTip(t, clone, "main")
	relBefore := remoteBranchTip(t, clone, release)
	out, err := runGS(clone, "submit", "--stack", "--squash")
	if err != nil {
		t.Fatalf("submit --stack: %v\n%s", err, out)
	}
	if strings.Contains(out, "not reset") {
		t.Errorf("submit left the branch unreset:\n%s", out)
	}
	if got := remoteBranchTip(t, clone, "main"); got != mainBefore {
		t.Errorf("main moved: %s -> %s", mainBefore, got)
	}
	relAfter := remoteBranchTip(t, clone, release)
	if relAfter == relBefore {
		t.Fatalf("%s did not move; the stack did not land into it", release)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if isAncestorIn(clone, mainBefore, relAfter) {
		t.Errorf("main's commit landed on %s", release)
	}
	if got := revParse(t, clone, "refs/heads/retarget-me"); got != relAfter {
		t.Errorf("local retarget-me = %s after the land, want the release tip %s", got, relAfter)
	}

	out, err = runGS(clone, "cleanup")
	if err != nil {
		t.Fatalf("gs cleanup: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "symbolic-ref", "--short", "HEAD")); got != "main" {
		t.Errorf("cleanup left HEAD on %s, want main\n%s", got, out)
	}
	if refExists(clone, "refs/heads/retarget-me") {
		t.Errorf("cleanup kept the local branch\n%s", out)
	}
	if strings.TrimSpace(mustGitIn(t, clone, "ls-remote", "origin", "refs/heads/retarget-me")) != "" {
		t.Errorf("cleanup kept the remote branch\n%s", out)
	}
}

// TestCleanupAfterReleaseStackLands: once a stack that landed into a release
// branch is fully landed, plain gs cleanup judges the branch's content
// against the release branch (main lacks it) and still returns to main.
func TestCleanupAfterReleaseStackLands(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "release/4.x")
	commitNewFile(t, clone, "rel.txt", "rel\n", "release-only fix")
	mustGS(t, clone, "push")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat", "release/4.x")
	commitNewFile(t, clone, "f.txt", "f\n", "fix on release")
	mustGS(t, clone, "push")
	mustGS(t, clone, "review", "create", "-t", "fix on release", "--base", "release/4.x")
	if out, err := runGS(clone, "submit", "R1", "--squash"); err != nil {
		t.Fatalf("submit R1: %v\n%s", err, out)
	}

	out, err := runGS(clone, "cleanup")
	if err != nil {
		t.Fatalf("gs cleanup after the release stack landed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "symbolic-ref", "--short", "HEAD")); got != "main" {
		t.Errorf("cleanup left HEAD on %s, want main\n%s", got, out)
	}
	if refExists(clone, "refs/heads/feat") {
		t.Errorf("cleanup kept feat\n%s", out)
	}
}
