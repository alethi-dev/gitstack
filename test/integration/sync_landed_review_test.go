//go:build integration

package integration_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// landAsOwner lands reviewID (and every open review below it) through the
// HTTP API, the way automerge or a web land does: the clone that pushed the
// stack is never told, so its branch and manifest still hold the landed
// review.
func landAsOwner(t *testing.T, repo, reviewID string) {
	t.Helper()
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID+"/land", map[string]any{}, nil)
	if got := reviewStatus(t, repo, reviewID); got != "landed" {
		t.Fatalf("%s status after land = %q; want landed", reviewID, got)
	}
}

// commitReviewOnLandedStack commits a new file on top of a stack whose bottom
// already landed behind the clone's back, carving it as a new review. The
// carve's push is refused (the clone's stack still holds the landed review),
// so the new review exists only in the local manifest.
func commitReviewOnLandedStack(t *testing.T, clone, file, title string) {
	t.Helper()
	writeFile(t, clone, file, file+"\n")
	mustGS(t, clone, "add", file)
	out, err := runGS(clone, "commit", "-m", title, "--review", "-t", title)
	if err == nil {
		t.Fatalf("commit --review on a landed stack pushed; want the push refused:\n%s", out)
	}
	if !strings.Contains(out, "created R") {
		t.Fatalf("commit --review did not carve the review:\n%s", out)
	}
	if !strings.Contains(out, "next: gs sync") {
		t.Errorf("the refused push should point at gs sync, which can repair it:\n%s", out)
	}
}

// assertSyncedOntoMain checks the end state after a sync recovered a stack
// whose lower reviews landed: local and server manifests list want, the
// branch tip is one commit per remaining review on top of origin/main, and
// the server branch and manifest agree with HEAD.
func assertSyncedOntoMain(t *testing.T, repo, clone, out string, want []string) {
	t.Helper()
	if got := manifestIDs(t, clone); !slices.Equal(got, want) {
		t.Errorf("local manifest after sync = %v; want %v\n%s", got, want, out)
	}
	if got := storedManifestIDs(t, repo); !slices.Equal(got, want) {
		t.Errorf("server manifest after sync = %v; want %v\n%s", got, want, out)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	head := revParse(t, clone, "HEAD")
	if base := revParse(t, clone, fmt.Sprintf("HEAD~%d", len(want))); base != revParse(t, clone, "origin/main") {
		t.Errorf("HEAD~%d = %s; want origin/main %s (landed commits must leave the branch)\n%s",
			len(want), base, revParse(t, clone, "origin/main"), mustGitIn(t, clone, "log", "--oneline", "-6"))
	}
	if got := remoteBranchTip(t, clone, "feat"); got != head {
		t.Errorf("server feat = %s; want HEAD %s", got, head)
	}
	if got := serverManifest(t, repo, "feat").BranchTip; got != head {
		t.Errorf("server manifest branch tip = %s; want HEAD %s", got, head)
	}
	for _, id := range want {
		if _, commits := serverReviewBase(t, repo, id); len(commits) != 1 {
			t.Errorf("%s commits on the server = %v; want its one commit", id, commits)
		}
	}
}

// TestSyncAfterSquashLandDropsLandedReview is the 2026-10-16 wedge: a
// single-review stack squash-lands on the server (automerge), the clone
// never syncs, and a new commit is carved on top as a new review whose push
// is refused. gs sync must drop the landed review and its commits, rebase
// the new review onto main, and push it, instead of looping between
// `gs sync` and `gs push`.
func TestSyncAfterSquashLandDropsLandedReview(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1 = A-B")
	landAsOwner(t, repo, "R1")
	commitReviewOnLandedStack(t, clone, "c.txt", "R2 = C")

	out := mustGS(t, clone, "sync")
	if !strings.Contains(out, "R1") || !strings.Contains(out, "landed") {
		t.Errorf("sync should say it dropped the landed R1:\n%s", out)
	}
	assertSyncedOntoMain(t, repo, clone, out, []string{"R2"})

	// The loop's second half: a follow-up sync and push are no-ops.
	if out, err := runGS(clone, "sync"); err != nil {
		t.Errorf("second sync: %v\n%s", err, out)
	}
	if out, err := runGS(clone, "push"); err != nil {
		t.Errorf("push after sync: %v\n%s", err, out)
	}
}

// TestSyncAfterSquashLandWithPendingForce: the clone already restacked the
// stale stack onto main once (an older gs did, leaving the landed review's
// commits as empty commits and a pending force recorded) before syncing
// again. Sync must still drop the landed review and push.
func TestSyncAfterSquashLandWithPendingForce(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "A")
	commitNewFile(t, clone, "b.txt", "b\n", "B")
	reviewCreate(t, clone, "HEAD~2..HEAD", "R1 = A-B")
	landAsOwner(t, repo, "R1")
	commitReviewOnLandedStack(t, clone, "c.txt", "R2 = C")
	// Recreate what an older gs left behind: it rebased the whole stack onto
	// main (R1's commits became empty commits, still on the branch), remapped
	// the manifest onto them, and recorded a pending force, the sidecar the
	// ahead-of-server heal reads as proof the clone is only ahead.
	mustGitIn(t, clone, "fetch", "-q", "origin")
	fork := strings.TrimSpace(mustGitIn(t, clone, "merge-base", "feat", "origin/main"))
	mustGitIn(t, clone, "rebase", "-q", "--empty=keep", "--onto", "origin/main", fork, "feat")
	m := loadManifest(t, clone)
	m.Reviews[0].TipSHA = revParse(t, clone, "HEAD~1")
	m.Reviews[1].TipSHA = revParse(t, clone, "HEAD")
	m.BranchTip = revParse(t, clone, "HEAD")
	if err := manifest.Save(clone, m); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(clone, "feat"); err != nil {
		t.Fatal(err)
	}

	out := mustGS(t, clone, "sync")
	assertSyncedOntoMain(t, repo, clone, out, []string{"R2"})
	if got := strings.TrimSpace(mustGitIn(t, clone, "show", "HEAD:c.txt")); got != "c.txt" {
		t.Errorf("c.txt at HEAD = %q; want R2's content kept", got)
	}
}

// TestSyncAfterPartialLandKeepsLocalReview: the bottom of a two-review stack
// lands behind the clone's back (the server restacks the upper review onto
// main), and the clone carves a third review on top. Sync must drop the
// landed review, keep both open ones, and push.
func TestSyncAfterPartialLandKeepsLocalReview(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, 2)
	landAsOwner(t, repo, "R1")
	commitReviewOnLandedStack(t, clone, "c.txt", "R3 = C")

	out := mustGS(t, clone, "sync")
	assertSyncedOntoMain(t, repo, clone, out, []string{"R2", "R3"})
}

// TestSyncAfterPartialLandKeepsUnpushedAmend: the upper review of a
// two-review stack is amended locally (recording a pending force) while the
// bottom review lands behind the clone's back. Sync must drop the landed
// review and push the amended upper review instead of healing the clone as
// "ahead of the server" and sending it back to a push the server refuses.
func TestSyncAfterPartialLandKeepsUnpushedAmend(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, 2)
	writeFile(t, clone, "r2.txt", "r2 amended\n")
	mustGS(t, clone, "add", "r2.txt")
	mustGS(t, clone, "amend", "--no-edit")
	landAsOwner(t, repo, "R1")

	out := mustGS(t, clone, "sync")
	assertSyncedOntoMain(t, repo, clone, out, []string{"R2"})
	if got := strings.TrimSpace(mustGitIn(t, clone, "show", "HEAD:r2.txt")); got != "r2 amended" {
		t.Errorf("r2.txt at HEAD = %q; want the unpushed amend kept", got)
	}
}

// TestSyncAfterPartialLandAdoptsServerRestack: the bottom of a three-review
// stack lands behind the clone's back and the server restacks the two
// reviews above it onto main. The clone has nothing the server lacks, so
// sync must take the server's restack as it is: no local replay, and no
// patchset the server did not already record.
func TestSyncAfterPartialLandAdoptsServerRestack(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	buildNReviewStack(t, clone, 3)
	landAsOwner(t, repo, "R1")
	before := map[string]int{}
	for _, id := range []string{"R2", "R3"} {
		before[id] = len(serverPatchsets(t, repo, id))
	}
	serverTip := serverManifest(t, repo, "feat").BranchTip

	out := mustGS(t, clone, "sync")
	assertSyncedOntoMain(t, repo, clone, out, []string{"R2", "R3"})
	if !strings.HasPrefix(out, "dropped R1 from the stack (landed on main)\n") {
		t.Errorf("sync should first say it dropped the landed R1:\n%s", out)
	}
	for _, id := range []string{"R2", "R3"} {
		if got := serverPatchsets(t, repo, id); len(got) != before[id] {
			t.Errorf("%s patchsets %d -> %d after sync; want the server's restack kept (latest %+v)\n%s",
				id, before[id], len(got), got[len(got)-1], out)
		}
	}
	if head := revParse(t, clone, "HEAD"); head != serverTip {
		t.Errorf("HEAD after sync = %s; want the server's restacked tip %s\n%s", head, serverTip, out)
	}
	if out, err := runGS(clone, "push"); err != nil {
		t.Errorf("push after sync: %v\n%s", err, out)
	}
	for _, id := range []string{"R2", "R3"} {
		if got := serverPatchsets(t, repo, id); len(got) != before[id] {
			t.Errorf("%s patchsets %d -> %d after a no-change push", id, before[id], len(got))
		}
	}
}
