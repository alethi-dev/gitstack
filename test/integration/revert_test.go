//go:build integration

package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func worktreeHas(t *testing.T, dir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

// TestRevertLandedStackViaBranch is the end-to-end happy path: land a
// two-review squash stack, `gs revert --branch feat` carves a two-review
// forward-revert stack on a new branch, and landing it removes the files from
// main.
func TestRevertLandedStackViaBranch(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "r1.txt", "r1\n", "R1 commit")
	commitNewFile(t, clone, "r2.txt", "r2\n", "R2 commit")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add r1")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add r2")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "--stack", "--squash")

	// Revert the whole landed branch.
	out := mustGS(t, clone, "revert", "--branch", "feat")
	if !strings.Contains(out, "Revert") {
		t.Fatalf("revert output missing carved reviews:\n%s", out)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); got != "revert-feat" {
		t.Fatalf("current branch = %q; want revert-feat", got)
	}

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("revert stack has %d reviews; want 2 (%s)", len(m.Reviews), manifestJSON(m))
	}
	// Bottom review reverts the top of the original stack (R2), so its title is
	// "Revert: add r2".
	if got := reviewTitle(t, repo, m.Reviews[0].ReviewID); got != "Revert: add r2" {
		t.Errorf("bottom revert review title = %q; want %q", got, "Revert: add r2")
	}
	if got := reviewTitle(t, repo, m.Reviews[1].ReviewID); got != "Revert: add r1" {
		t.Errorf("top revert review title = %q; want %q", got, "Revert: add r1")
	}

	// Land the revert stack and confirm the files are gone from main.
	for _, r := range m.Reviews {
		lgtmAs(t, bobToken, repo, r.ReviewID)
	}
	mustGS(t, clone, "submit", "--stack", "--squash")

	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGS(t, clone, "sync")
	if worktreeHas(t, clone, "r1.txt") {
		t.Errorf("r1.txt still present on main after revert landed")
	}
	if worktreeHas(t, clone, "r2.txt") {
		t.Errorf("r2.txt still present on main after revert landed")
	}
}

// TestRevertByReviewID reverts a single landed review addressed by id (not
// --branch) and confirms landing it removes just that review's file.
func TestRevertByReviewID(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "r1.txt", "r1\n", "R1 commit")
	commitNewFile(t, clone, "r2.txt", "r2\n", "R2 commit")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add r1")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add r2")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "--stack", "--squash")

	// Revert only R2 (the top review) by id.
	mustGS(t, clone, "revert", "R2")
	if got := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); got != "revert-r2" {
		t.Fatalf("current branch = %q; want revert-r2", got)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("revert stack has %d reviews; want 1 (%s)", len(m.Reviews), manifestJSON(m))
	}
	lgtmAs(t, bobToken, repo, m.Reviews[0].ReviewID)
	mustGS(t, clone, "submit", "--stack", "--squash")

	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGS(t, clone, "sync")
	if worktreeHas(t, clone, "r2.txt") {
		t.Errorf("r2.txt should be reverted from main")
	}
	if !worktreeHas(t, clone, "r1.txt") {
		t.Errorf("r1.txt must remain (only R2 was reverted)")
	}
}

// TestRevertMergeLandedReview reverts a review that landed with a merge
// commit before history went linear, which needs `git revert -m 1`, and
// confirms the change is removed. Lands no longer make merge commits, so
// the old land is written into the server's repo by hand.
func TestRevertMergeLandedReview(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat-merge-rev", "merge target")
	seedPastMergeLand(t, repo, clone, "R1")
	if got := landedMergeKind(t, repo, "R1"); got != "merge" {
		t.Fatalf("precondition: landed kind = %q; want merge", got)
	}

	mustGS(t, clone, "revert", "R1")
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("revert stack has %d reviews; want 1", len(m.Reviews))
	}
	lgtmAs(t, bobToken, repo, m.Reviews[0].ReviewID)
	mustGS(t, clone, "submit", "--stack", "--squash")

	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGS(t, clone, "sync")
	if worktreeHas(t, clone, "a.txt") || worktreeHas(t, clone, "b.txt") {
		t.Errorf("merge-landed review's files should be reverted from main")
	}
}

// TestRevertConflictContinue exercises the conflict recovery flow: reverting a
// lower review whose file a later review changed conflicts; the user resolves,
// runs gs revert --continue, and the revert lands.
func TestRevertConflictContinue(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "v1\n", "R1 adds shared")
	commitNewFile(t, clone, "shared.txt", "v2\n", "R2 modifies shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add shared")
	reviewCreate(t, clone, "HEAD~1..HEAD", "modify shared")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "--stack", "--squash")

	// Reverting only R1 (which added the file) conflicts with R2's later change.
	out, err := runGS(clone, "revert", "R1")
	if err == nil {
		t.Fatalf("expected revert R1 to pause on conflict; got success:\n%s", out)
	}
	if !strings.Contains(out, "conflict") || !strings.Contains(out, "gs revert --continue") {
		t.Fatalf("expected a conflict + continue hint; got:\n%s", out)
	}
	// The recovery banner surfaces via gs status.
	if st := mustGS(t, clone, "status"); !strings.Contains(st, "! revert in progress") || !strings.Contains(st, "gs revert --continue") {
		t.Errorf("gs status missing revert recovery banner; got:\n%s", st)
	}

	// Resolve by completing the revert (remove the file), then continue.
	if err := os.Remove(filepath.Join(clone, "shared.txt")); err != nil {
		t.Fatal(err)
	}
	mustGS(t, clone, "add", "shared.txt")
	mustGS(t, clone, "revert", "--continue")

	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("revert stack has %d reviews; want 1 (%s)", len(m.Reviews), manifestJSON(m))
	}
	lgtmAs(t, bobToken, repo, m.Reviews[0].ReviewID)
	mustGS(t, clone, "submit", "--stack", "--squash")
	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGS(t, clone, "sync")
	if worktreeHas(t, clone, "shared.txt") {
		t.Errorf("shared.txt should be gone after the resolved revert landed")
	}
}

// TestRevertAbort starts a conflicting revert then aborts, expecting a return
// to the original branch with the revert branch deleted.
func TestRevertAbort(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "v1\n", "R1 adds shared")
	commitNewFile(t, clone, "shared.txt", "v2\n", "R2 modifies shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "add shared")
	reviewCreate(t, clone, "HEAD~1..HEAD", "modify shared")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "--stack", "--squash")

	if _, err := runGS(clone, "revert", "R1"); err == nil {
		t.Fatal("expected revert R1 to conflict")
	}
	if !refExists(clone, "refs/heads/revert-r1") {
		t.Fatal("precondition: revert-r1 branch should exist while paused")
	}

	mustGS(t, clone, "revert", "--abort")
	if got := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); got != "feat" {
		t.Errorf("after abort current branch = %q; want feat", got)
	}
	if refExists(clone, "refs/heads/revert-r1") {
		t.Errorf("revert-r1 branch should be deleted after abort")
	}
	// A fresh gs command must not see a lingering recovery state.
	if st := mustGS(t, clone, "status"); strings.Contains(st, "revert --continue") {
		t.Errorf("status still shows a paused revert after abort:\n%s", st)
	}
}

// TestRevertRebaseLandedReview reverts a review that landed by rebase as
// its two commits: gs revert makes one revert commit undoing both, and
// landing it removes the review's files from main.
func TestRevertRebaseLandedReview(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat-rebase-rev", "rebase target")
	lgtmAs(t, bobToken, repo, "R1")
	mustGS(t, clone, "submit", "R1", "--rebase")
	if got := landedMergeKind(t, repo, "R1"); got != "rebase" {
		t.Fatalf("precondition: landed kind = %q; want rebase", got)
	}
	revertAndCheckRanges(t, repo, clone, []string{"R1"}, "rebase target")
	landRevertAndCheckGone(t, repo, clone, []string{"a.txt", "b.txt"}, nil)
}

// rebaseLandedBatch lands, by rebase in one land, R1 ("add r1", two
// commits) and R2 ("add r2", one commit) on branch feat.
func rebaseLandedBatch(t *testing.T) (repo, clone string) {
	t.Helper()
	repo, clone = newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "r1a.txt", "r1a\n", "R1 first commit")
	commitNewFile(t, clone, "r1b.txt", "r1b\n", "R1 second commit")
	commitNewFile(t, clone, "r2.txt", "r2\n", "R2 commit")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~3..HEAD~1", "add r1")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add r2")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "--stack", "--rebase")
	for _, id := range []string{"R1", "R2"} {
		if got := landedMergeKind(t, repo, id); got != "rebase" {
			t.Fatalf("precondition: %s landed kind = %q; want rebase", id, got)
		}
	}
	return repo, clone
}

// revertAndCheckRanges runs gs revert args and checks the revert stack: one
// review per reverted review, titled in revert order, each one commit whose
// subject reverts the review's title.
func revertAndCheckRanges(t *testing.T, repo, clone string, args []string, titles ...string) {
	t.Helper()
	mustGS(t, clone, append([]string{"revert"}, args...)...)
	m := loadManifest(t, clone)
	if len(m.Reviews) != len(titles) {
		t.Fatalf("revert stack has %d reviews; want %d (%s)", len(m.Reviews), len(titles), manifestJSON(m))
	}
	parent := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "origin/main"))
	for i, row := range m.Reviews {
		if got := reviewTitle(t, repo, row.ReviewID); got != "Revert: "+titles[i] {
			t.Errorf("revert review %d title = %q; want %q", i, got, "Revert: "+titles[i])
		}
		if p := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", row.TipSHA+"^")); p != parent {
			t.Errorf("revert of %q is more than one commit (parent %s, want %s)", titles[i], p, parent)
		}
		if subj := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s", row.TipSHA)); subj != `Revert "`+titles[i]+`"` {
			t.Errorf("revert commit subject = %q; want %q", subj, `Revert "`+titles[i]+`"`)
		}
		parent = row.TipSHA
	}
}

// landRevertAndCheckGone lands the checked-out revert stack and checks
// main: gone files are gone, kept files remain.
func landRevertAndCheckGone(t *testing.T, repo, clone string, gone, kept []string) {
	t.Helper()
	for _, r := range loadManifest(t, clone).Reviews {
		lgtmAs(t, bobToken, repo, r.ReviewID)
	}
	mustGS(t, clone, "submit", "--stack", "--squash")
	mustGitIn(t, clone, "checkout", "-q", "main")
	mustGS(t, clone, "sync")
	for _, f := range gone {
		if worktreeHas(t, clone, f) {
			t.Errorf("%s still on main after the revert landed", f)
		}
	}
	for _, f := range kept {
		if !worktreeHas(t, clone, f) {
			t.Errorf("%s should remain on main", f)
		}
	}
}

// TestRevertRebaseBatchLand reverts a two-review rebase land: both
// together (newest first), and each review alone.
func TestRevertRebaseBatchLand(t *testing.T) {
	t.Parallel()
	t.Run("together", func(t *testing.T) {
		t.Parallel()
		repo, clone := rebaseLandedBatch(t)
		revertAndCheckRanges(t, repo, clone, []string{"--branch", "feat"}, "add r2", "add r1")
		landRevertAndCheckGone(t, repo, clone, []string{"r1a.txt", "r1b.txt", "r2.txt"}, nil)
	})
	t.Run("the top review alone", func(t *testing.T) {
		t.Parallel()
		repo, clone := rebaseLandedBatch(t)
		revertAndCheckRanges(t, repo, clone, []string{"R2"}, "add r2")
		landRevertAndCheckGone(t, repo, clone, []string{"r2.txt"}, []string{"r1a.txt", "r1b.txt"})
	})
	t.Run("the bottom review alone", func(t *testing.T) {
		t.Parallel()
		repo, clone := rebaseLandedBatch(t)
		revertAndCheckRanges(t, repo, clone, []string{"R1"}, "add r1")
		landRevertAndCheckGone(t, repo, clone, []string{"r1a.txt", "r1b.txt"}, []string{"r2.txt"})
	})
}

// TestRevertRebaseLandConflictContinue reverts a rebase land whose file a
// later review changed: the one revert commit pauses on the conflict like a
// squash land's, and gs revert --continue finishes it with the same
// message.
func TestRevertRebaseLandConflictContinue(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "shared.txt", "v1\n", "R1 adds shared")
	commitNewFile(t, clone, "other.txt", "o\n", "R1 adds other")
	commitNewFile(t, clone, "shared.txt", "v2\n", "R2 modifies shared")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~3..HEAD~1", "add shared")
	reviewCreate(t, clone, "HEAD~1..HEAD", "modify shared")
	mustGS(t, clone, "push")
	lgtmAs(t, bobToken, repo, "R1")
	lgtmAs(t, bobToken, repo, "R2")
	mustGS(t, clone, "submit", "--stack", "--rebase")

	out, err := runGS(clone, "revert", "R1")
	if err == nil || !strings.Contains(out, "gs revert --continue") {
		t.Fatalf("expected revert R1 to pause on a conflict; err %v:\n%s", err, out)
	}
	if err := os.Remove(filepath.Join(clone, "shared.txt")); err != nil {
		t.Fatal(err)
	}
	mustGS(t, clone, "add", "shared.txt")
	mustGS(t, clone, "revert", "--continue")

	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("revert stack has %d reviews; want 1 (%s)", len(m.Reviews), manifestJSON(m))
	}
	tip := m.Reviews[0].TipSHA
	if p, want := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", tip+"^")), strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "origin/main")); p != want {
		t.Errorf("the revert is more than one commit (parent %s, want %s)", p, want)
	}
	if subj := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s", tip)); subj != `Revert "add shared"` {
		t.Errorf("revert commit subject = %q", subj)
	}
	if body := mustGitIn(t, clone, "log", "-1", "--format=%b", tip); !strings.Contains(body, "This reverts commits ") {
		t.Errorf("revert commit body = %q; want it to name the reverted range", body)
	}
	landRevertAndCheckGone(t, repo, clone, []string{"shared.txt", "other.txt"}, nil)
}

// forgetLandedBase makes reviewID look like a rebase land from before lands
// recorded their base, optionally with its patchset changed (mutate).
func forgetLandedBase(t *testing.T, repo, reviewID string, mutate func(r *store.Review)) {
	t.Helper()
	if err := storetest.Mutate(context.Background(), suiteBare(t, repo), reviewID, func(r *store.Review) error {
		if r.LandedBaseSHA == "" {
			t.Fatalf("precondition: %s recorded no landed base", reviewID)
		}
		r.LandedBaseSHA = ""
		if mutate != nil {
			mutate(r)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestRevertOlderRebaseLand reverts rebase lands recorded before their base
// was: the server derives it, by id and by --branch.
func TestRevertOlderRebaseLand(t *testing.T) {
	t.Parallel()
	repo, clone := rebaseLandedBatch(t)
	forgetLandedBase(t, repo, "R1", nil)
	forgetLandedBase(t, repo, "R2", nil)
	revertAndCheckRanges(t, repo, clone, []string{"--branch", "feat"}, "add r2", "add r1")
	landRevertAndCheckGone(t, repo, clone, []string{"r1a.txt", "r1b.txt", "r2.txt"}, nil)
}

// TestRevertRefusesUnderivableRebaseLand refuses an older rebase land whose
// commits on main are not the review's own (here, the record lists a
// commit main does not have), so where it starts cannot be told.
func TestRevertRefusesUnderivableRebaseLand(t *testing.T) {
	t.Parallel()
	repo, clone := buildSingleReviewBranch(t, "feat-rebase-rev", "rebase target")
	lgtmAs(t, bobToken, repo, "R1")
	mustGS(t, clone, "submit", "R1", "--rebase")
	bare := suiteBare(t, repo)
	main := strings.TrimSpace(cacheGit(t, bare, "rev-parse", "refs/heads/main"))
	mustGitIn(t, clone, "fetch", "-q", "origin", "main")
	extra := mustBareGit(t, filepath.Join(clone, ".git"), "commit-tree", "-p", main, "-m", "dropped when it landed", main+"~1^{tree}")
	// The server holds the commit, as it held the one the record names, on
	// a branch of its own off main.
	pushFixtureObjects(t, clone, repo, extra)
	forgetLandedBase(t, repo, "R1", func(r *store.Review) {
		ps := &r.Patchsets[len(r.Patchsets)-1]
		ps.CommitSHAs = append([]string{extra}, ps.CommitSHAs...)
	})

	out, err := runGS(clone, "revert", "R1")
	if err == nil {
		t.Fatalf("expected the revert to be refused; got:\n%s", out)
	}
	if !strings.Contains(out, "R1 landed via rebase") || !strings.Contains(out, "revert it manually") {
		t.Errorf("expected the rebase-land refusal; got:\n%s", out)
	}
	if refExists(clone, "refs/heads/revert-r1") {
		t.Errorf("a refused revert left its branch")
	}
}

// seedPastMergeLand lands reviewID on main the way the retired merge kind
// did: a two-parent merge of its tip into main, recorded on the review as
// landed_merge_kind "merge". No request makes that merge any more, so the
// fixture builds it in clone, pushes its objects through the server and
// moves main to it in the truth, behind the server.
func seedPastMergeLand(t *testing.T, repo, clone, reviewID string) {
	t.Helper()
	bare := suiteBare(t, repo)
	ctx := context.Background()
	rev, _, err := storetest.LoadReview(ctx, bare, reviewID)
	if err != nil {
		t.Fatal(err)
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	base := strings.TrimSpace(cacheGit(t, bare, "rev-parse", "refs/heads/main"))
	mustGitIn(t, clone, "fetch", "-q", "origin", "main")
	merge := mustBareGit(t, filepath.Join(clone, ".git"), "commit-tree", ps.TipTreeSHA, "-p", base, "-p", ps.TipSHA,
		"-m", "Merge "+rev.BranchName+" into main")
	pushFixtureObjects(t, clone, repo, merge)
	ns, name, _ := strings.Cut(repo, "/")
	truthMove(t, suiteDataDir(), serverRepoID(t, suiteDataDir(), ns, name), "refs/heads/main", base, merge)
	if err := storetest.Mutate(ctx, bare, reviewID, func(r *store.Review) error {
		r.Status = store.StatusLanded
		r.LandedMergeKind = store.MergeKindMerge
		r.LandedCommitSHA = merge
		r.LandedAt = time.Now().UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
