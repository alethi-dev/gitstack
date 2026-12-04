package cleanup

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestEnsureCleanPropagatesBookkeepingRootError(t *testing.T) {
	wd := bookkeepingRootFailureDir(t)
	if err := ensureClean(context.Background(), wd); err == nil {
		t.Fatal("ensureClean() error = nil, want root-resolution error")
	}
}

func bookkeepingRootFailureDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	wd := filepath.Join(root, "nested")
	if err := os.Mkdir(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *\" status \"*) echo '?? .gitstack/test'; exit 0;;\nesac\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return wd
}

func TestCleanupDeletesLandedBranchAndReturnsToMain(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	head := gitOut(t, wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    "feature",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Out:     &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return manifest.Clear(workdir)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Fatalf("HEAD = %q; want main", got)
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("feature branch still exists")
	}
	if !strings.Contains(out.String(), "deleted local branch feature; now on main") {
		t.Fatalf("missing cleanup output:\n%s", out.String())
	}
}

func TestCleanupDeletesRemoteBranchWhenRequested(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	runGit(t, wd, "push", "-q", "-u", "origin", "feature")
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature was not created")
	}
	head := gitOut(t, wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    "feature",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
	}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:      wd,
		Repo:         "tester/demo",
		Remote:       "origin",
		DeleteRemote: true,
		Out:          &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return manifest.Clear(workdir)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("local feature branch still exists")
	}
	if remoteBranchExists(t, wd, "feature") {
		t.Fatal("remote feature branch still exists")
	}
	for _, want := range []string{
		"deleted remote branch origin/feature",
		"deleted local branch feature; now on main",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("cleanup output missing %q:\n%s", want, out.String())
		}
	}
}

func TestCleanupRefusesBranchWhoseTreeDiffersFromMain(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "feature.txt", "feature\n", "feature")
	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Out:     &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return nil
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "content is not on") {
		t.Fatalf("err = %v; want unlanded-content refusal", err)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q; want feature", got)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupLeavesBranchWithOpenReviews: bare cleanup on a branch that still
// has reviews deletes nothing. That is a refusal, so it must exit non-zero
// (#299's bug class: it used to print a note and exit 0), matching the
// by-name path's open-review refusal.
func TestCleanupLeavesBranchWithOpenReviews(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	head := gitOut(t, wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    "feature",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Out:     &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return nil
	}, nil)
	if err == nil {
		t.Fatalf("cleanup that deleted nothing must fail; output:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "still has 1 review") {
		t.Fatalf("err = %q; want it to name the remaining review", err)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q; want feature", got)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupOnBaseIsNoOp: bare cleanup while standing on the base branch has
// nothing to do, which is not a refusal, so it stays exit 0.
func TestCleanupOnBaseIsNoOp(t *testing.T) {
	wd := setupOriginClone(t)
	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin", Out: &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("cleanup on the base branch must exit 0: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "on main; no branch to delete") {
		t.Fatalf("want the no-op line:\n%s", out.String())
	}
}

// TestCleanupClearsPendingForce: after the final review lands, the post-submit
// reconcile records pending-force for the branch (the remote ref still points
// at the old tip). There is no next push to drain it, so cleanup must remove
// the entry when it deletes the branch — a stale entry would grant a future
// branch reusing the name an unearned force-with-lease. Entries for other
// branches must survive.
func TestCleanupClearsPendingForce(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	head := gitOut(t, wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    "feature",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(wd, "feature"); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(wd, "other"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Out:     &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return manifest.Clear(workdir)
	}, nil)
	if err != nil {
		t.Fatalf("cleanup: %v\n%s", err, out.String())
	}
	pf, err := manifest.LoadPendingForce(wd)
	if err != nil {
		t.Fatal(err)
	}
	if pf == nil {
		t.Fatal("pending-force sidecar removed entirely; entry for other branch lost")
	}
	if len(pf.Branches) != 1 || pf.Branches[0] != "other" {
		t.Fatalf("pending-force = %v; want [other]", pf.Branches)
	}
}

// TestCleanupByNameClearsPendingForce: the by-name path must drop the deleted
// branch's pending-force entry too, and remove the sidecar when it was the
// last entry. This is also the path `gs worktree remove` composes with.
func TestCleanupByNameClearsPendingForce(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature") // same tip as main; content landed
	if err := manifest.AddPendingForce(wd, "feature"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		Out:     &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("cleanup by name: %v\n%s", err, out.String())
	}
	pf, err := manifest.LoadPendingForce(wd)
	if err != nil {
		t.Fatal(err)
	}
	if pf != nil {
		t.Fatalf("pending-force sidecar should be gone (last entry removed); got %v", pf.Branches)
	}
}

// TestCleanupByNameRefusalKeepsPendingForce: a refused cleanup (unlanded
// content) must not touch the branch's pending-force entry — the next push
// still needs its force-with-lease.
func TestCleanupByNameRefusalKeepsPendingForce(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "unlanded work")
	runGit(t, wd, "checkout", "-q", "main")
	if err := manifest.AddPendingForce(wd, "feature"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		Out:     &out,
	}, nil, landedReviews)
	if err == nil {
		t.Fatalf("cleanup should refuse unlanded content\n%s", out.String())
	}
	pf, err := manifest.LoadPendingForce(wd)
	if err != nil {
		t.Fatal(err)
	}
	if pf == nil || len(pf.Branches) != 1 || pf.Branches[0] != "feature" {
		t.Fatalf("pending-force should be untouched on refusal; got %+v", pf)
	}
}

// TestCleanupReconcilesDivergedBase reproduces the post-squash-land deadlock:
// a commit made on local main (here a spec doc) also became the bottom review
// of the stack, so the squash-land rewrote it into a NEW commit on origin/main.
// Local main now holds a commit not in origin/main's history -> non-ff
// divergence. cleanup must reconcile (reset) local main to origin/main itself,
// since its unique content is already landed, and finish deleting the branch —
// entirely via gs, with no raw `git reset` escape hatch.
func TestCleanupReconcilesDivergedBase(t *testing.T) {
	wd := setupOriginClone(t)
	seed := gitOut(t, wd, "rev-parse", "HEAD")
	// Commit X on local main (the spec doc) — becomes the stack's bottom review.
	x := commitFile(t, wd, "spec.md", "spec\n", "spec via gs on main")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	featTree := gitOut(t, wd, "rev-parse", "feature^{tree}")
	// Server squash-land: origin/main becomes a fresh squashed commit on seed
	// carrying the feature tree (so it contains X's content) but a different SHA
	// than X -> local main diverges from origin/main.
	squash := gitOut(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land stack")
	runGit(t, wd, "push", "-q", "-f", "origin", squash+":refs/heads/main")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    "feature",
		BranchTip: x,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: x}},
	}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Out:     &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return manifest.Clear(workdir)
	}, nil)
	if err != nil {
		t.Fatalf("cleanup should reconcile a diverged base, got error: %v\noutput:\n%s", err, out.String())
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Fatalf("HEAD = %q; want main", got)
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("feature branch still exists")
	}
	if got := gitOut(t, wd, "rev-parse", "refs/heads/main"); got != squash {
		t.Fatalf("local main = %s; want reconciled to origin/main %s", got, squash)
	}
	if !strings.Contains(out.String(), "deleted local branch feature; now on main") {
		t.Fatalf("missing cleanup output:\n%s", out.String())
	}
}

// TestCleanupRefusesUnsafeBaseReconcileButOffersForce locks in the safety gate
// and INVARIANT #2: when local main carries an unlanded commit (content NOT in
// origin/main), cleanup must NOT silently reset it away — but it must still
// leave a gs-native escape (`gs cleanup --force-base`), never a state exitable
// only via raw git. With ForceBase set, the reset proceeds.
func TestCleanupRefusesUnsafeBaseReconcileButOffersForce(t *testing.T) {
	setup := func(t *testing.T) (wd, squash string) {
		wd = setupOriginClone(t)
		seed := gitOut(t, wd, "rev-parse", "HEAD")
		commitFile(t, wd, "spec.md", "spec\n", "spec via gs on main") // X
		runGit(t, wd, "checkout", "-q", "-b", "feature")
		featTree := gitOut(t, wd, "rev-parse", "feature^{tree}")
		// Unlanded work Y on main, after branching feature, so it is NOT in the
		// landed feature tree and NOT in the squash.
		runGit(t, wd, "checkout", "-q", "main")
		y := commitFile(t, wd, "extra.txt", "unlanded\n", "Y unlanded on main")
		runGit(t, wd, "checkout", "-q", "feature")
		squash = gitOut(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land stack")
		runGit(t, wd, "push", "-q", "-f", "origin", squash+":refs/heads/main")
		if err := manifest.Save(wd, &manifest.Manifest{
			Branch:    "feature",
			BranchTip: gitOut(t, wd, "rev-parse", "feature"),
			Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: gitOut(t, wd, "rev-parse", "feature")}},
		}); err != nil {
			t.Fatal(err)
		}
		_ = y
		return wd, squash
	}

	t.Run("refuses without force and points at a gs verb", func(t *testing.T) {
		wd, _ := setup(t)
		var out bytes.Buffer
		err := run(context.Background(), Options{
			Workdir: wd, Repo: "tester/demo", Remote: "origin", Out: &out,
		}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
			return manifest.Clear(workdir)
		}, nil)
		if err == nil {
			t.Fatalf("cleanup should refuse to discard unlanded work; output:\n%s", out.String())
		}
		if !strings.Contains(err.Error(), "gs cleanup --force-base") {
			t.Fatalf("error must offer a gs-native escape (gs cleanup --force-base); got: %v", err)
		}
		if !branchExists(t, wd, "feature") {
			t.Fatal("feature branch should be left intact when reconcile is refused")
		}
	})

	t.Run("force-base reconciles", func(t *testing.T) {
		wd, squash := setup(t)
		var out bytes.Buffer
		err := run(context.Background(), Options{
			Workdir: wd, Repo: "tester/demo", Remote: "origin", ForceBase: true, Out: &out,
		}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
			return manifest.Clear(workdir)
		}, nil)
		if err != nil {
			t.Fatalf("cleanup --force-base should reconcile, got: %v\n%s", err, out.String())
		}
		if got := gitOut(t, wd, "rev-parse", "refs/heads/main"); got != squash {
			t.Fatalf("local main = %s; want forced reset to %s", got, squash)
		}
		if branchExists(t, wd, "feature") {
			t.Fatal("feature branch still exists after forced reconcile")
		}
	})
}

// TestCleanupByNameDiscardUnlandedDeletesLocalOnly: --discard-unlanded is the
// consent-bearing escape for a junk branch. It bypasses the squash-aware
// content check, prints the commits it discards, deletes the LOCAL branch, and
// leaves the remote alone (the server may still hold the content as patchset
// refs).
func TestCleanupByNameDiscardUnlandedDeletesLocalOnly(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "abandoned experiment")
	runGit(t, wd, "push", "-q", "-u", "origin", "feature")
	runGit(t, wd, "checkout", "-q", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Out:             &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("discard-unlanded should delete a junk branch: %v\n%s", err, out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("local feature branch should be deleted")
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("remote feature branch must survive (nothing remote is deleted)")
	}
	for _, want := range []string{"abandoned experiment", "not on origin/main", "deleted local branch feature"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, out.String())
		}
	}
}

// TestCleanupByNameDiscardUnlandedRefusesOpenReviews: even with the escape, a
// branch the server still reports as having open reviews is active work, not
// junk — the open-review gate must still refuse.
func TestCleanupByNameDiscardUnlandedRefusesOpenReviews(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "wip.txt", "wip\n", "wip")
	runGit(t, wd, "checkout", "-q", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Config:          &config.Config{Server: "http://localhost:0"},
		Out:             &out,
	}, nil, openReviews)
	if err == nil || !strings.Contains(err.Error(), "open review") {
		t.Fatalf("err = %v; want open-review refusal even under --discard-unlanded", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch must survive an open-review refusal")
	}
}

// TestCleanupByNameDiscardUnlandedRefusesBranchInWorktree: the escape still
// cannot delete a branch checked out in a worktree (git refuses, and the branch
// is clearly not junk if it's checked out somewhere).
func TestCleanupByNameDiscardUnlandedRefusesBranchInWorktree(t *testing.T) {
	wd := setupOriginClone(t)
	wt := filepath.Join(wd, ".worktrees", "feature")
	runGit(t, wd, "worktree", "add", "-q", "-b", "feature", wt)

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Out:             &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "checked out") {
		t.Fatalf("err = %v; want checked-out-in-worktree refusal", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupDiscardUnlandedRefusesCurrentBranch: the escape targets a branch
// you are NOT on; deleting the branch under HEAD is refused with a gs-native
// next step.
func TestCleanupDiscardUnlandedRefusesCurrentBranch(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "unlanded")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Out:             &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "checked out") {
		t.Fatalf("err = %v; want refusal to discard the current branch", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupDiscardUnlandedRequiresBranchName: the escape needs an explicit
// branch name.
func TestCleanupDiscardUnlandedRequiresBranchName(t *testing.T) {
	wd := setupOriginClone(t)

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		DiscardUnlanded: true,
		Out:             &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "branch name") {
		t.Fatalf("err = %v; want a missing-branch-name error", err)
	}
}

// TestCleanupDiscardUnlandedRejectsDryRun: the two flags express contradictory
// intents (query vs. force-delete) and must not be combined.
func TestCleanupDiscardUnlandedRejectsDryRun(t *testing.T) {
	wd := setupOriginClone(t)

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DryRun:          true,
		DiscardUnlanded: true,
		Out:             &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("err = %v; want mutually-exclusive rejection", err)
	}
}

// TestCleanupDiscardUnlandedWarnsWhenServerUnavailable: with the content gate
// bypassed, the open-review gate is the only server-side protection left. When
// the server is configured but unreachable the gate cannot run, so discard must
// still proceed (junk branches often have no server presence) BUT print a note
// that the gate was not verified, rather than silently implying it passed.
func TestCleanupDiscardUnlandedWarnsWhenServerUnavailable(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "junk")
	runGit(t, wd, "checkout", "-q", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Config:          &config.Config{Server: "http://localhost:0"},
		Out:             &out,
	}, nil, erroringReviews)
	if err != nil {
		t.Fatalf("discard should still proceed when the server is unreachable: %v\n%s", err, out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("local feature branch should be deleted")
	}
	if !strings.Contains(out.String(), "could not verify") {
		t.Fatalf("output should warn that the open-review gate was not verified:\n%s", out.String())
	}
}

// TestCleanupDiscardUnlandedNoWarnWhenNothingDiscarded: the unverified-server
// note belongs to the discard path. When the branch's content is already on
// the base, --discard-unlanded degenerates into a plain landed delete and must
// not claim it is "discarding" anything, even with the server unreachable.
func TestCleanupDiscardUnlandedNoWarnWhenNothingDiscarded(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "landed.txt", "landed\n", "landed work")
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "merge", "-q", "--ff-only", "feature")
	runGit(t, wd, "push", "-q", "origin", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Config:          &config.Config{Server: "http://localhost:0"},
		Out:             &out,
	}, nil, erroringReviews)
	if err != nil {
		t.Fatalf("landed branch should still be deleted: %v\n%s", err, out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("local feature branch should be deleted")
	}
	for _, absent := range []string{"could not verify", "discarding"} {
		if strings.Contains(out.String(), absent) {
			t.Fatalf("output must not mention %q for a landed delete:\n%s", absent, out.String())
		}
	}
}

// TestCleanupDiscardUnlandedListsOnlyUnlandedCommits: the informed-consent
// listing is patch-aware like the gate it backs — a commit whose patch already
// landed on the base (cherry-pick) is not about to be lost and must not be
// listed; the genuinely unlanded commit must be.
func TestCleanupDiscardUnlandedListsOnlyUnlandedCommits(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	landed := commitFile(t, wd, "landed.txt", "landed\n", "cherry-landed work")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "genuinely unlanded work")
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "cherry-pick", landed)
	runGit(t, wd, "push", "-q", "origin", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:         wd,
		Repo:            "tester/demo",
		Remote:          "origin",
		Branch:          "feature",
		DiscardUnlanded: true,
		Out:             &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("discard-unlanded should delete the branch: %v\n%s", err, out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("local feature branch should be deleted")
	}
	if !strings.Contains(out.String(), "genuinely unlanded work") {
		t.Fatalf("output must list the unlanded commit:\n%s", out.String())
	}
	if strings.Contains(out.String(), "cherry-landed work") {
		t.Fatalf("output must not list the patch-equivalent (already landed) commit:\n%s", out.String())
	}
}

// erroringReviews is a reviewsFunc stub that fails, simulating an unreachable
// server.
func erroringReviews(context.Context, *config.Config, string, string) ([]reviewclient.ReviewSummary, error) {
	return nil, fmt.Errorf("dial tcp: connection refused")
}

// landedReviews is a reviewsFunc stub reporting one landed review.
func landedReviews(context.Context, *config.Config, string, string) ([]reviewclient.ReviewSummary, error) {
	return []reviewclient.ReviewSummary{{ReviewID: "R1", Status: "landed"}}, nil
}

// openReviews is a reviewsFunc stub reporting one still-open review.
func openReviews(context.Context, *config.Config, string, string) ([]reviewclient.ReviewSummary, error) {
	return []reviewclient.ReviewSummary{{ReviewID: "R1", Status: "open"}}, nil
}

// noReviews is a reviewsFunc stub reporting zero reviews for the branch — the
// server-checked-but-empty case, distinct from erroringReviews (server
// unreachable, serverChecked stays false).
func noReviews(context.Context, *config.Config, string, string) ([]reviewclient.ReviewSummary, error) {
	return []reviewclient.ReviewSummary{}, nil
}

// TestCleanupByNameFromBase cleans a landed branch by name while main is
// checked out: HEAD must not move and both branch refs must go away.
func TestCleanupByNameFromBase(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature") // same tip as main; content landed
	runGit(t, wd, "push", "-q", "origin", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:      wd,
		Repo:         "tester/demo",
		Remote:       "origin",
		Branch:       "feature",
		DeleteRemote: true,
		Out:          &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("cleanup by name: %v\n%s", err, out.String())
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Fatalf("HEAD = %q; want main (must not move)", got)
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("local feature branch still exists")
	}
	if remoteBranchExists(t, wd, "feature") {
		t.Fatal("remote feature branch still exists")
	}
	for _, want := range []string{"deleted remote branch origin/feature", "deleted local branch feature"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, out.String())
		}
	}
}

// TestCleanupByNameSquashLandedContent deletes a branch whose commits were
// squash-landed: the SHAs are NOT ancestors of main (git branch --merged
// would refuse) but the content is upstream, which is what counts.
func TestCleanupByNameSquashLandedContent(t *testing.T) {
	wd := setupOriginClone(t)
	seed := gitOut(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "feat.txt", "feature\n", "feature work")
	featTree := gitOut(t, wd, "rev-parse", "feature^{tree}")
	runGit(t, wd, "checkout", "-q", "main")
	// Squash-land on origin/main: new SHA, same content.
	squash := gitOut(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land feature")
	runGit(t, wd, "push", "-q", "-f", "origin", squash+":refs/heads/main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		Out:     &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("cleanup by name after squash-land: %v\n%s", err, out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("feature branch still exists")
	}
}

// TestCleanupByNameRefusesUnlandedContent refuses when the branch carries
// commits whose content is not upstream, even though the server reports all
// its reviews closed.
func TestCleanupByNameRefusesUnlandedContent(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "unlanded work")
	runGit(t, wd, "checkout", "-q", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		Out:     &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "not deleting") {
		t.Fatalf("err = %v; want unlanded-content refusal", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupByNameRefusesOpenReviews refuses when the server still reports
// open reviews on the branch.
func TestCleanupByNameRefusesOpenReviews(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		Config:  &config.Config{Server: "http://localhost:0"},
		Out:     &out,
	}, nil, openReviews)
	if err == nil || !strings.Contains(err.Error(), "open review") {
		t.Fatalf("err = %v; want open-reviews refusal", err)
	}
	// A leftover review from an earlier stack (issue #301) blocks here too;
	// the refusal names the abandon that retires it.
	if !strings.Contains(err.Error(), "gs review abandon R1") {
		t.Errorf("err = %v; want the gs review abandon way out", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupByNameRemoteOnly cleans up a leftover remote branch after the
// local one is already gone — no more recreating the branch just to delete it.
func TestCleanupByNameRemoteOnly(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature was not created")
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir:      wd,
		Repo:         "tester/demo",
		Remote:       "origin",
		Branch:       "feature",
		DeleteRemote: true,
		Out:          &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("remote-only cleanup: %v\n%s", err, out.String())
	}
	if remoteBranchExists(t, wd, "feature") {
		t.Fatal("remote feature branch still exists")
	}
	if !strings.Contains(out.String(), "deleted remote branch origin/feature") {
		t.Fatalf("output missing remote deletion:\n%s", out.String())
	}
}

// TestCleanupByNameRefusesBranchInWorktree refuses to delete a branch that is
// checked out in a linked worktree and names the worktree path.
func TestCleanupByNameRefusesBranchInWorktree(t *testing.T) {
	wd := setupOriginClone(t)
	wt := filepath.Join(wd, ".worktrees", "feature")
	runGit(t, wd, "worktree", "add", "-q", "-b", "feature", wt)

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		Out:     &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "checked out") {
		t.Fatalf("err = %v; want checked-out-in-worktree refusal", err)
	}
	if !strings.Contains(err.Error(), wt) && !strings.Contains(err.Error(), "feature") {
		t.Fatalf("err should name the worktree: %v", err)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("feature branch was deleted")
	}
}

// TestCleanupInsideWorktreeDetachesInsteadOfFailing runs cleanup inside a
// linked worktree while the base branch is checked out in the primary
// checkout. Cleanup used to die with git's "'main' is already checked out"
// error; it must instead skip the base checkout, say where the base lives,
// detach, and finish deleting the branch.
func TestCleanupInsideWorktreeDetachesInsteadOfFailing(t *testing.T) {
	wd := setupOriginClone(t)
	wt := filepath.Join(wd, ".worktrees", "feature")
	runGit(t, wd, "worktree", "add", "-q", "-b", "feature", wt)

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wt,
		Repo:    "tester/demo",
		Remote:  "origin",
		Out:     &out,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return manifest.Clear(workdir)
	}, landedReviews)
	if err != nil {
		t.Fatalf("cleanup inside worktree: %v\n%s", err, out.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("feature branch still exists")
	}
	// The worktree must be left detached at the base tip, not on a branch.
	if got := gitOut(t, wt, "rev-parse", "HEAD"); got != gitOut(t, wd, "rev-parse", "refs/remotes/origin/main") {
		t.Fatalf("worktree HEAD = %s; want origin/main tip", got)
	}
	if exec.Command("git", "-C", wt, "symbolic-ref", "--quiet", "HEAD").Run() == nil {
		t.Fatal("worktree HEAD should be detached")
	}
	if !strings.Contains(out.String(), "checked out at") {
		t.Fatalf("output should say where the base branch lives:\n%s", out.String())
	}
	// The primary checkout must be untouched.
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Fatalf("primary HEAD = %q; want main", got)
	}
}

// TestCleanupDryRunLandedExitsZero: --dry-run answers "would cleanup delete
// this branch?" without deleting anything — the landed-state query external
// tools can call. Squash-landed content (different SHAs) must pass.
func TestCleanupDryRunLandedExitsZero(t *testing.T) {
	wd := setupOriginClone(t)
	seed := gitOut(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "feat.txt", "feature\n", "feature work")
	featTree := gitOut(t, wd, "rev-parse", "feature^{tree}")
	runGit(t, wd, "checkout", "-q", "main")
	squash := gitOut(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land feature")
	runGit(t, wd, "push", "-q", "-f", "origin", squash+":refs/heads/main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd,
		Repo:    "tester/demo",
		Remote:  "origin",
		Branch:  "feature",
		DryRun:  true,
		Out:     &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("dry-run on landed branch: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "fully landed") {
		t.Fatalf("want fully-landed verdict:\n%s", out.String())
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("--dry-run must not delete the branch")
	}
}

func TestCleanupDryRunUnlandedFails(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "unlanded.txt", "unlanded\n", "unlanded work")
	runGit(t, wd, "checkout", "-q", "main")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", DryRun: true, Out: &out,
	}, nil, landedReviews)
	if err == nil || !strings.Contains(err.Error(), "not on") {
		t.Fatalf("err = %v; want unlanded-content verdict", err)
	}
}

func TestCleanupDryRunOpenReviewsFails(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", DryRun: true,
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, openReviews)
	if err == nil || !strings.Contains(err.Error(), "open review") {
		t.Fatalf("err = %v; want open-review verdict", err)
	}
	if !strings.Contains(err.Error(), "gs review abandon R1") {
		t.Errorf("err = %v; want the gs review abandon way out", err)
	}
}

// TestCleanupDryRunRemoteOnlyZeroReviewsFails is the regression test for
// https://github.com/alethi-dev/gitstack/issues/155: a branch with no local
// ref (already deleted locally) whose server-side review list is empty must
// NOT be declared "fully landed" by dry-run. Zero reviews is not proof of
// landing — real-world orphan branches report no reviews of their own when
// their work landed under a different branch name (e.g. a GitHub-mirrored PR
// carved under a synthetic gh-pr/<n> label, later abandoned once the same
// content landed via a separately-carved stack). The real deletion path
// (shouldDeleteRemoteBranch / remoteDeletionVerdict) already refuses this
// case ("server did not report closed reviews"); dry-run must match.
func TestCleanupDryRunRemoteOnlyZeroReviewsFails(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature was not created")
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", DryRun: true,
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, noReviews)
	if err == nil {
		t.Fatalf("dry-run should refuse a remote-only branch the server reports zero reviews for; output:\n%s", out.String())
	}
	if strings.Contains(out.String(), "fully landed") {
		t.Fatalf("dry-run must not claim fully landed when it verified nothing:\n%s", out.String())
	}
}

// TestCleanupDryRunRemoteOnlyClosedReviewPasses is the counterpart guard: a
// remote-only branch whose server-reported reviews are non-empty and all
// closed (landed/merged/abandoned) must still pass dry-run, so the fix above
// doesn't flip the bug into a false negative.
func TestCleanupDryRunRemoteOnlyClosedReviewPasses(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature was not created")
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", DryRun: true,
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("dry-run on remote-only branch with closed reviews should pass: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "fully landed") {
		t.Fatalf("want fully-landed verdict:\n%s", out.String())
	}
}

// TestCleanupDryRunRemoteOnlyZeroReviewsForcePasses: --force flips the
// zero-reviews dry-run refusal into a landed verdict, mirroring what --force
// actually does on the real deletion path below.
func TestCleanupDryRunRemoteOnlyZeroReviewsForcePasses(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", DryRun: true, Force: true,
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, noReviews)
	if err != nil {
		t.Fatalf("forced dry-run on zero-review remote-only branch should pass: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "fully landed") {
		t.Fatalf("want fully-landed verdict:\n%s", out.String())
	}
}

// stubGitStackOrigin pins remoteLooksLikeGitStack to true for one test so the
// review-count gate (forceableReviewGate) is reachable end-to-end: a test
// remote can never look like a real http(s) GitStack origin (see
// TestForceableReviewGate for why). Not safe under t.Parallel.
func stubGitStackOrigin(t *testing.T) {
	t.Helper()
	orig := remoteLooksLikeGitStack
	remoteLooksLikeGitStack = func(context.Context, string, string, *config.Config, string) bool { return true }
	t.Cleanup(func() { remoteLooksLikeGitStack = orig })
}

// TestCleanupDryRunPredictsKeptRemoteZeroReviews is the regression test for
// https://github.com/alethi-dev/gitstack/issues/154: a branch whose content is
// fully on main but for which the server reports NO review state (created
// outside the review flow). The real cleanup deletes the local branch and
// keeps the remote ("server did not report closed reviews"); dry-run used to
// say "cleanup would delete it" — promising a deletion the real run then
// declined. Dry-run must evaluate the same gate and report the same verdict —
// local deleted, remote kept, same reason — while still exiting 0 (the branch
// IS fully landed; scripts rely on that exit contract).
func TestCleanupDryRunPredictsKeptRemoteZeroReviews(t *testing.T) {
	stubGitStackOrigin(t)
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature") // same tip as main; content landed
	runGit(t, wd, "push", "-q", "origin", "feature")

	opts := Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature",
		Config: &config.Config{Server: "http://localhost:0"},
	}
	const reason = "server did not report closed reviews"

	var dry bytes.Buffer
	dryOpts := opts
	dryOpts.DryRun = true
	dryOpts.Out = &dry
	if err := run(context.Background(), dryOpts, nil, noReviews); err != nil {
		t.Fatalf("dry-run must exit 0 for a fully landed branch: %v\n%s", err, dry.String())
	}
	if !strings.Contains(dry.String(), "fully landed") {
		t.Fatalf("dry-run verdict must still say fully landed:\n%s", dry.String())
	}
	if !strings.Contains(dry.String(), "keep the remote branch origin/feature ("+reason+")") {
		t.Fatalf("dry-run must predict the kept remote with the real gate's reason:\n%s", dry.String())
	}
	if strings.Contains(dry.String(), "would delete it") {
		t.Fatalf("dry-run must not promise a full deletion the real run declines:\n%s", dry.String())
	}
	if !branchExists(t, wd, "feature") || !remoteBranchExists(t, wd, "feature") {
		t.Fatal("--dry-run must not delete anything")
	}

	// The real run must act exactly as predicted: local deleted, remote kept
	// for the same reason.
	var real bytes.Buffer
	realOpts := opts
	realOpts.Out = &real
	if err := run(context.Background(), realOpts, nil, noReviews); err != nil {
		t.Fatalf("real cleanup: %v\n%s", err, real.String())
	}
	if !strings.Contains(real.String(), "kept remote branch origin/feature ("+reason+")") {
		t.Fatalf("real run should keep the remote for the predicted reason:\n%s", real.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("real run should delete the local branch, as predicted")
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("real run should keep the remote branch, as predicted")
	}
}

// TestCleanupDryRunCurrentBranchPredictsKeptRemote covers the same #154
// divergence on the no-argument flow (run/shouldDeleteRemoteBranch rather
// than runByName/remoteDeletionVerdict): bare `gs cleanup --dry-run` on the
// checked-out branch must predict the kept remote that bare `gs cleanup` then
// produces.
func TestCleanupDryRunCurrentBranchPredictsKeptRemote(t *testing.T) {
	stubGitStackOrigin(t)
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature") // same tree as main
	runGit(t, wd, "push", "-q", "-u", "origin", "feature")

	cfg := &config.Config{Server: "http://localhost:0"}
	const reason = "server did not report closed reviews"

	var dry bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		DryRun: true, Config: cfg, Out: &dry,
	}, nil, noReviews)
	if err != nil {
		t.Fatalf("dry-run: %v\n%s", err, dry.String())
	}
	if !strings.Contains(dry.String(), "keep the remote branch origin/feature ("+reason+")") {
		t.Fatalf("dry-run must predict the kept remote:\n%s", dry.String())
	}

	var real bytes.Buffer
	err = run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Config: cfg, Out: &real,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return nil
	}, noReviews)
	if err != nil {
		t.Fatalf("real cleanup: %v\n%s", err, real.String())
	}
	if !strings.Contains(real.String(), "kept remote branch origin/feature ("+reason+")") {
		t.Fatalf("real run should keep the remote for the predicted reason:\n%s", real.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("real run should delete the local branch, as predicted")
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("real run should keep the remote branch, as predicted")
	}
}

// TestCleanupCurrentBranchSquashLandedAfterBaseMoves deletes the checked-out
// branch after its commits were squash-landed and main moved on. This is the
// same squash-aware content decision as named cleanup: the branch tree need
// not equal the newer base tree when all of its changes are already there.
// Dry-run must predict the real deletion.
func TestCleanupCurrentBranchSquashLandedAfterBaseMoves(t *testing.T) {
	wd := setupOriginClone(t)
	seed := gitOut(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "feature.txt", "feature\n", "feature work")
	commitFile(t, wd, "second.txt", "second\n", "more feature work")
	featureTree := gitOut(t, wd, "rev-parse", "feature^{tree}")
	runGit(t, wd, "checkout", "-q", "main")
	// Land the feature as a new commit, then advance main independently.
	squash := gitOut(t, wd, "commit-tree", featureTree, "-p", seed, "-m", "squash: land feature")
	runGit(t, wd, "reset", "-q", "--hard", squash)
	commitFile(t, wd, "later.txt", "later\n", "main moves on")
	runGit(t, wd, "push", "-q", "origin", "main")
	runGit(t, wd, "checkout", "-q", "feature")

	var dry bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		DryRun: true, Out: &dry,
	}, nil, nil)
	if err != nil {
		t.Fatalf("dry-run must exit 0 for a fully landed branch: %v\n%s", err, dry.String())
	}
	if !strings.Contains(dry.String(), "cleanup would delete the local branch") {
		t.Fatalf("dry-run must predict deletion of squash-landed content:\n%s", dry.String())
	}

	var real bytes.Buffer
	err = run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin", Out: &real,
	}, func(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("real cleanup after squash-land: %v\n%s", err, real.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("real run must delete the squash-landed branch")
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Fatalf("HEAD = %q; want main", got)
	}
}

// TestCleanupCurrentBranchRefusesUnlandedMergeResolution pins the no-argument
// cleanup path against a merge delta that `git cherry` omits. Both ordinary
// feature commits landed as patch-equivalents, but the feature merge added
// r=1 while main later added r=2, so cleanup must leave both branch refs and
// HEAD untouched.
func TestCleanupCurrentBranchRefusesUnlandedMergeResolution(t *testing.T) {
	wd := setupOriginClone(t)
	seed := gitOut(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	a := commitFile(t, wd, "a.txt", "a\n", "add a")
	runGit(t, wd, "checkout", "-q", "-b", "sibling", seed)
	b := commitFile(t, wd, "b.txt", "b\n", "add b")
	runGit(t, wd, "checkout", "-q", "feature")
	runGit(t, wd, "merge", "-q", "--no-ff", "--no-commit", "sibling")
	if err := os.WriteFile(filepath.Join(wd, "r.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wd, "add", "r.txt")
	runGit(t, wd, "commit", "-q", "-m", "merge with resolution")
	runGit(t, wd, "push", "-q", "-u", "origin", "feature")

	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "reset", "-q", "--hard", a)
	runGit(t, wd, "cherry-pick", b)
	commitFile(t, wd, "r.txt", "2\n", "rework resolution")
	runGit(t, wd, "push", "-q", "origin", "main")
	runGit(t, wd, "checkout", "-q", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin", Out: &out,
	}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "content is not on") {
		t.Fatalf("err = %v; want unlanded-content refusal\n%s", err, out.String())
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q; want feature", got)
	}
	if !branchExists(t, wd, "feature") {
		t.Fatal("local feature branch was deleted")
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("remote feature branch was deleted")
	}
}

// TestCleanupDryRunForcePredictsForcedRemoteDelete: with --force the real run
// deletes the zero-review remote (printing a forced note); dry-run must
// predict the same outcome, note included.
func TestCleanupDryRunForcePredictsForcedRemoteDelete(t *testing.T) {
	stubGitStackOrigin(t)
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")

	opts := Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", Force: true,
		Config: &config.Config{Server: "http://localhost:0"},
	}

	var dry bytes.Buffer
	dryOpts := opts
	dryOpts.DryRun = true
	dryOpts.Out = &dry
	if err := run(context.Background(), dryOpts, nil, noReviews); err != nil {
		t.Fatalf("forced dry-run: %v\n%s", err, dry.String())
	}
	for _, want := range []string{"cleanup would delete it", "server did not report closed reviews; forced"} {
		if !strings.Contains(dry.String(), want) {
			t.Fatalf("forced dry-run output missing %q:\n%s", want, dry.String())
		}
	}
	if !branchExists(t, wd, "feature") || !remoteBranchExists(t, wd, "feature") {
		t.Fatal("--dry-run must not delete anything")
	}

	var real bytes.Buffer
	realOpts := opts
	realOpts.Out = &real
	if err := run(context.Background(), realOpts, nil, noReviews); err != nil {
		t.Fatalf("forced real cleanup: %v\n%s", err, real.String())
	}
	if remoteBranchExists(t, wd, "feature") {
		t.Fatalf("forced real run should delete the remote branch, as predicted:\n%s", real.String())
	}
	if branchExists(t, wd, "feature") {
		t.Fatal("forced real run should delete the local branch")
	}
}

// TestCleanupDryRunKeepRemotePredictsKeptRemote: --keep-remote is an explicit
// keep; dry-run must attribute the kept remote to the flag, not to a gate.
func TestCleanupDryRunKeepRemotePredictsKeptRemote(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", DryRun: true, KeepRemote: true,
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("dry-run --keep-remote: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "keep the remote branch origin/feature (--keep-remote)") {
		t.Fatalf("want kept-remote prediction attributed to --keep-remote:\n%s", out.String())
	}
}

// TestCleanupByNameRemoteOnlyZeroReviewsFails is the regression test for
// https://github.com/alethi-dev/gitstack/issues/299: with no local branch and
// no reviews on the server, the review gate keeps the remote, so the run
// deletes nothing. It used to print "nothing to delete" and exit 0, which
// reads as success; it must fail like dry-run does, naming the reason and
// --force, and leave the remote and its pending-force entry alone.
func TestCleanupByNameRemoteOnlyZeroReviewsFails(t *testing.T) {
	stubGitStackOrigin(t)
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")
	if err := manifest.AddPendingForce(wd, "feature"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature",
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, noReviews)
	if err == nil {
		t.Fatalf("cleanup that deleted nothing must fail; output:\n%s", out.String())
	}
	for _, want := range []string{"server reported no reviews", "origin/feature", "--force"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %q; want it to mention %q", err, want)
		}
	}
	if strings.Contains(out.String(), "nothing to delete") {
		t.Fatalf("a refusal must not print the no-op line:\n%s", out.String())
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature must be kept")
	}
	pf, err := manifest.LoadPendingForce(wd)
	if err != nil {
		t.Fatal(err)
	}
	if pf == nil || len(pf.Branches) != 1 || pf.Branches[0] != "feature" {
		t.Fatalf("pending-force should be untouched on refusal; got %+v", pf)
	}
}

// TestCleanupByNameRemoteOnlyServerUnavailableFails: the other gate reasons
// that keep a remote-only branch (here the server check failing) are
// refusals too, so the run must fail rather than report "nothing to delete".
func TestCleanupByNameRemoteOnlyServerUnavailableFails(t *testing.T) {
	stubGitStackOrigin(t)
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature",
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, erroringReviews)
	if err == nil || !strings.Contains(err.Error(), "server check unavailable") {
		t.Fatalf("err = %v; want a refusal naming the unavailable server check\n%s", err, out.String())
	}
	if strings.Contains(err.Error(), "--force") {
		t.Fatalf("--force does not bypass an unavailable server check; err = %q", err)
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature must be kept")
	}
}

// TestCleanupByNameNothingToDoExitsZero: outcomes that delete nothing without
// any gate refusing stay exit 0 — the branch is gone everywhere, the caller
// asked to keep the remote, or --discard-unlanded (local only) has no local
// branch to discard.
func TestCleanupByNameNothingToDoExitsZero(t *testing.T) {
	stubGitStackOrigin(t)
	cases := []struct {
		name       string
		pushRemote bool
		opts       func(*Options)
	}{
		{name: "absent locally and remotely", opts: func(*Options) {}},
		{name: "keep-remote", pushRemote: true, opts: func(o *Options) { o.KeepRemote = true }},
		{name: "discard-unlanded", pushRemote: true, opts: func(o *Options) { o.DiscardUnlanded = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wd := setupOriginClone(t)
			if tc.pushRemote {
				runGit(t, wd, "branch", "feature")
				runGit(t, wd, "push", "-q", "origin", "feature")
				runGit(t, wd, "branch", "-D", "feature")
			}
			var out bytes.Buffer
			opts := Options{
				Workdir: wd, Repo: "tester/demo", Remote: "origin",
				Branch: "feature",
				Config: &config.Config{Server: "http://localhost:0"},
				Out:    &out,
			}
			tc.opts(&opts)
			if err := run(context.Background(), opts, nil, noReviews); err != nil {
				t.Fatalf("nothing-to-do cleanup must exit 0: %v\n%s", err, out.String())
			}
			if !strings.Contains(out.String(), "nothing to delete for branch feature") {
				t.Fatalf("want the no-op line:\n%s", out.String())
			}
			if strings.Contains(out.String(), "kept remote branch") {
				t.Fatalf("no gate kept anything; the kept line is misleading:\n%s", out.String())
			}
			if tc.pushRemote && !remoteBranchExists(t, wd, "feature") {
				t.Fatal("origin/feature must be kept")
			}
		})
	}
}

// TestForceableReviewGate is a pure unit test of the decision --force
// changes: an empty review list (the orphan-branch case — the server has no
// review recorded under this branch's own name) is refused by default and
// permitted under Force; a non-empty list always passes regardless of Force,
// since by the time either caller reaches this gate it has already refused
// any non-terminal review status on its own.
//
// This is deliberately not an end-to-end test through run(): the surrounding
// remoteLooksLikeGitStack check needs the configured remote URL's scheme/host
// to match cfg.Server, and `git remote get-url` always reports the fully
// insteadOf-resolved (i.e. actually-fetchable) URL — so a test remote can't
// simultaneously look like an http(s) GitStack origin and resolve to a local
// bare repo. TestCleanupByNameRemoteOnly covers the surrounding delete flow
// with DeleteRemote forced true for the same reason.
func TestForceableReviewGate(t *testing.T) {
	empty := []reviewclient.ReviewSummary{}
	closed := []reviewclient.ReviewSummary{{ReviewID: "R1", Status: "abandoned"}}

	if ok, reason := forceableReviewGate(empty, false); ok || reason == "" {
		t.Fatalf("empty reviews, no force: got (%v, %q); want refused with a reason", ok, reason)
	}
	if ok, reason := forceableReviewGate(empty, true); !ok || reason == "" {
		t.Fatalf("empty reviews, force: got (%v, %q); want permitted with an explanatory note", ok, reason)
	}
	if ok, reason := forceableReviewGate(closed, false); !ok || reason != "" {
		t.Fatalf("closed reviews, no force: got (%v, %q); want permitted, no note", ok, reason)
	}
	if ok, reason := forceableReviewGate(closed, true); !ok || reason != "" {
		t.Fatalf("closed reviews, force: got (%v, %q); want permitted, no note (force is a no-op here)", ok, reason)
	}
}

// TestCleanupByNameForceDoesNotOverrideOpenReview: --force only bypasses the
// "server reported nothing" case. A genuinely open review is a hard refusal
// regardless of --force — deleting a branch someone is actively reviewing is
// a different, much riskier operation than this flag is meant to cover.
func TestCleanupByNameForceDoesNotOverrideOpenReview(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	runGit(t, wd, "push", "-q", "origin", "feature")
	runGit(t, wd, "branch", "-D", "feature")

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		Branch: "feature", Force: true,
		Config: &config.Config{Server: "http://localhost:0"},
		Out:    &out,
	}, nil, openReviews)
	if err == nil {
		t.Fatalf("--force must not delete a branch with a genuinely open review; output:\n%s", out.String())
	}
	if !remoteBranchExists(t, wd, "feature") {
		t.Fatal("origin/feature should still exist")
	}
}

// Dry-run on the current branch (no argument) must not move HEAD or sync.
func TestCleanupDryRunCurrentBranch(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature") // same tree as main

	var out bytes.Buffer
	err := run(context.Background(), Options{
		Workdir: wd, Repo: "tester/demo", Remote: "origin",
		DryRun: true, Out: &out,
	}, nil, landedReviews)
	if err != nil {
		t.Fatalf("dry-run on current branch: %v\n%s", err, out.String())
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q; want feature (dry-run must not move it)", got)
	}
}

func TestMain(m *testing.M) { os.Exit(gittest.Run(m)) }

// originClone is a checkout of main, one seed commit, tracking a bare origin
// that holds the same main. Built once; setupOriginClone copies it.
var originClone = gittest.NewTemplate(func(t *testing.T, root string) struct{} {
	origin := filepath.Join(root, "origin.git")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitNoDir(t, "init", "-q", "--bare", "--initial-branch=main", origin)
	runGit(t, work, "init", "-q", "-b", "main")
	runGit(t, work, "config", "user.name", "t")
	runGit(t, work, "config", "user.email", "t@example.com")
	commitFile(t, work, "README.md", "hello\n", "seed")
	runGit(t, work, "remote", "add", "origin", origin)
	runGit(t, work, "push", "-q", "-u", "origin", "main")
	runGit(t, work, "remote", "set-head", "origin", "main")
	return struct{}{}
})

// setupOriginClone returns the work checkout of a private copy of
// originClone; its origin is the copy's own origin.git beside it.
func setupOriginClone(t *testing.T) string {
	t.Helper()
	root, _ := originClone.Copy(t)
	return filepath.Join(root, "work")
}

func commitFile(t *testing.T, wd, path, body, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, path), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wd, "add", path)
	runGit(t, wd, "commit", "-q", "-m", msg)
	return gitOut(t, wd, "rev-parse", "HEAD")
}

func branchExists(t *testing.T, wd, branch string) bool {
	t.Helper()
	return exec.Command("git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

func remoteBranchExists(t *testing.T, wd, branch string) bool {
	t.Helper()
	origin := gitOut(t, wd, "config", "--get", "remote.origin.url")
	return exec.Command("git", "--git-dir", origin, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

func runGit(t *testing.T, wd string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func runGitNoDir(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitOut(t *testing.T, wd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// TestCleanupNeverPushedBranchSaysNothingAboutRemote: a landed branch that was
// never pushed has no remote branch, so no path may report one as kept,
// deleted, or about to be. `gs worktree remove` on such a branch used to print
// "kept remote branch origin/<branch>" though origin had no such branch.
// The pushed counterparts (TestCleanupDryRunPredictsKeptRemoteZeroReviews,
// TestCleanupDryRunCurrentBranchPredictsKeptRemote,
// TestCleanupDryRunKeepRemotePredictsKeptRemote,
// TestCleanupDryRunForcePredictsForcedRemoteDelete,
// TestCleanupByNameFromBase) still report the remote they keep or delete.
func TestCleanupNeverPushedBranchSaysNothingAboutRemote(t *testing.T) {
	cfg := &config.Config{Server: "http://localhost:0"}
	cases := []struct {
		name       string
		gitstack   bool // stub the remote as the GitStack origin
		checkout   bool // clean up the checked-out branch (bare gs cleanup)
		opts       Options
		reviews    reviewsFunc
		wantOut    string
		keepsLocal bool
	}{
		{name: "by name, zero reviews", gitstack: true, opts: Options{Config: cfg}, reviews: noReviews, wantOut: "deleted local branch feature"},
		{name: "by name, no server config", opts: Options{}, reviews: noReviews, wantOut: "deleted local branch feature"},
		{name: "by name, server unavailable", gitstack: true, opts: Options{Config: cfg}, reviews: erroringReviews, wantOut: "deleted local branch feature"},
		{name: "by name, force", gitstack: true, opts: Options{Config: cfg, Force: true}, reviews: noReviews, wantOut: "deleted local branch feature"},
		{name: "by name, delete-remote", opts: Options{DeleteRemote: true}, reviews: landedReviews, wantOut: "deleted local branch feature"},
		{name: "current branch, zero reviews", gitstack: true, checkout: true, opts: Options{Config: cfg}, reviews: noReviews, wantOut: "deleted local branch feature; now on main"},
		{name: "current branch, delete-remote", checkout: true, opts: Options{DeleteRemote: true}, reviews: landedReviews, wantOut: "deleted local branch feature; now on main"},
		{name: "dry-run, zero reviews", gitstack: true, opts: Options{Config: cfg, DryRun: true}, reviews: noReviews, wantOut: "cleanup would delete the local branch", keepsLocal: true},
		{name: "dry-run, force", gitstack: true, opts: Options{Config: cfg, DryRun: true, Force: true}, reviews: noReviews, wantOut: "cleanup would delete the local branch", keepsLocal: true},
		{name: "dry-run, keep-remote", opts: Options{Config: cfg, DryRun: true, KeepRemote: true}, reviews: landedReviews, wantOut: "cleanup would delete the local branch", keepsLocal: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.gitstack {
				stubGitStackOrigin(t)
			}
			wd := setupOriginClone(t)
			if tc.checkout {
				runGit(t, wd, "checkout", "-q", "-b", "feature") // same tree as main
			} else {
				runGit(t, wd, "branch", "feature")
			}
			var out bytes.Buffer
			opts := tc.opts
			opts.Workdir, opts.Repo, opts.Remote, opts.Out = wd, "tester/demo", "origin", &out
			if !tc.checkout {
				opts.Branch = "feature"
			}
			noSync := func(context.Context, *config.Config, string, string, io.Writer) error { return nil }
			if err := run(context.Background(), opts, noSync, tc.reviews); err != nil {
				t.Fatalf("cleanup: %v\n%s", err, out.String())
			}
			if strings.Contains(out.String(), "remote branch") {
				t.Fatalf("origin has no feature branch; output must not mention one:\n%s", out.String())
			}
			if !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("output missing %q:\n%s", tc.wantOut, out.String())
			}
			if got := branchExists(t, wd, "feature"); got != tc.keepsLocal {
				t.Fatalf("local feature exists = %v; want %v", got, tc.keepsLocal)
			}
		})
	}
}
