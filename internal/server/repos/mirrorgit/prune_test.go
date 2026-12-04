package mirrorgit

import (
	"context"
	"strings"
	"testing"
)

func branchExists(t *testing.T, bare, branch string) bool {
	t.Helper()
	out, _ := gitOut(context.Background(), bare, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+branch)
	return strings.TrimSpace(out) != ""
}

func pruneActionFor(rep PruneReport, branch string) PruneAction {
	for _, a := range rep.Actions {
		if a.Branch == branch {
			return a
		}
	}
	return PruneAction{Branch: branch, Action: "<absent>"}
}

// mergedBranch sets up "feature" at a commit that is an ancestor of main on both
// sides (i.e. already merged), and returns the repos + the feature tip.
func mergedBranch(t *testing.T) (gs, gh, feat string) {
	t.Helper()
	gs, gh, base := pullRepos(t)
	feat = commitOnParent(t, gs, base, "feature work")
	main := commitOnParent(t, gs, feat, "merge feature into main")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", main)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", feat)
	// Mirror both refs to the github bare.
	mustGit(t, "", "--git-dir", gs, "push", gh, "refs/heads/main:refs/heads/main")
	mustGit(t, "", "--git-dir", gs, "push", gh, "refs/heads/feature:refs/heads/feature")
	return gs, gh, feat
}

func TestPruneDeletesMergedBranchBothSides(t *testing.T) {
	gs, gh, _ := mergedBranch(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneDeleted {
		t.Fatalf("feature action = %q; want %q", a.Action, PruneDeleted)
	}
	if branchExists(t, gs, "feature") {
		t.Error("feature still exists in the bare repo; want deleted")
	}
	if branchExists(t, gh, "feature") {
		t.Error("feature still exists on github; want deleted")
	}
}

func TestPruneKeepsUnmergedBranch(t *testing.T) {
	gs, gh, base := pullRepos(t)
	main := commitOnParent(t, gs, base, "main work")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", main)
	// A sibling of main, not an ancestor, whose change main does not have.
	// (An empty-tree sibling would add nothing and count as landed by content.)
	feat := commitFiles(t, gs, base, "unmerged feature", map[string]string{"feature.txt": "feature\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", feat)

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptNotMerged {
		t.Fatalf("feature action = %q; want %q", a.Action, PruneKeptNotMerged)
	}
	if !branchExists(t, gs, "feature") {
		t.Error("unmerged feature was deleted; want kept")
	}
}

func TestPruneKeepsProtectedBranch(t *testing.T) {
	gs, gh, _ := mergedBranch(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{
		Protected: func(b string) bool { return b == "feature" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptProtected {
		t.Fatalf("feature action = %q; want %q", a.Action, PruneKeptProtected)
	}
	if !branchExists(t, gs, "feature") {
		t.Error("protected feature was deleted; want kept")
	}
}

// A branch the repo's policy keeps survives on both sides and says why,
// even when a request-level keep glob matches it too.
func TestPruneKeepsPolicyBranch(t *testing.T) {
	gs, gh, _ := mergedBranch(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{
		PolicyKeep: func(b string) bool { return b == "feature" || b == "main" },
		Protected:  func(b string) bool { return b == "feature" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptPolicy || !a.Protected || a.Merged {
		t.Fatalf("feature = %+v; want %q, protected, merge check skipped", a, PruneKeptPolicy)
	}
	if a := pruneActionFor(rep, "main"); a.Action != PruneKeptProtected {
		t.Fatalf("main action = %q; want %q (the default branch reports as itself)", a.Action, PruneKeptProtected)
	}
	if !branchExists(t, gs, "feature") || !branchExists(t, gh, "feature") {
		t.Error("policy-kept feature was deleted; want kept on both sides")
	}
}

func TestPruneNeverDeletesDefault(t *testing.T) {
	gs, gh, _ := mergedBranch(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "main"); a.Action != PruneKeptProtected {
		t.Fatalf("main action = %q; want %q (default branch must never be deleted)", a.Action, PruneKeptProtected)
	}
	if !branchExists(t, gs, "main") {
		t.Fatal("default branch main was deleted")
	}
}

func TestPruneDryRunDeletesNothing(t *testing.T) {
	gs, gh, _ := mergedBranch(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneDeleted {
		t.Fatalf("feature action = %q; want planned %q", a.Action, PruneDeleted)
	}
	if !branchExists(t, gs, "feature") {
		t.Error("dry-run deleted the local branch")
	}
	if !branchExists(t, gh, "feature") {
		t.Error("dry-run deleted the github branch")
	}
}

func TestPruneDeletesLocalOnlyWhenAbsentOnGitHub(t *testing.T) {
	gs, gh, base := pullRepos(t)
	main := commitOnParent(t, gs, base, "main work")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", main)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", base) // merged, local-only

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneDeletedLocal {
		t.Fatalf("feature action = %q; want %q", a.Action, PruneDeletedLocal)
	}
	if branchExists(t, gs, "feature") {
		t.Error("local-only merged feature still exists; want deleted")
	}
}

// A branch that moves between the merge check and the delete must survive:
// the delete is conditional on the tip the check saw.
func TestPruneDeleteRefusesMovedTip(t *testing.T) {
	gs, gh, feat := mergedBranch(t)
	moved := commitOnParent(t, gs, feat, "pushed after the check")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", moved)

	if err := deleteBranch(context.Background(), gs, gh, "feature", feat, false); err == nil {
		t.Fatal("deleteBranch removed a branch whose tip moved; want an error")
	}
	if got := localTip(t, gs, "feature"); got != moved {
		t.Fatalf("feature tip = %s; want the moved tip %s kept", got, moved)
	}
}

// A GitHub branch that differs from the bare repo's (work pushed to GitHub the
// mirror has not pulled) was not checked, so the plan keeps it on both sides,
// and says so in the dry run as well as the real run.
func TestPruneKeepsGitHubBranchAtAnotherTip(t *testing.T) {
	gs, gh, feat := mergedBranch(t)
	ghOnly := commitOnParent(t, gh, feat, "pushed straight to github")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/feature", ghOnly)

	for _, dry := range []bool{true, false} {
		rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{DryRun: dry})
		if err != nil {
			t.Fatal(err)
		}
		if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptDiverged {
			t.Fatalf("dry=%v: feature = %+v; want %q", dry, a, PruneKeptDiverged)
		}
	}
	if !branchExists(t, gh, "feature") {
		t.Error("github feature at an unchecked tip was deleted; want kept")
	}
	if !branchExists(t, gs, "feature") {
		t.Error("bare-repo feature was deleted; want kept")
	}
}

// If GitHub moves between the plan and the delete, the lease refuses the push
// and the bare-repo branch survives too.
func TestPruneDeleteRefusesMovedGitHubTip(t *testing.T) {
	gs, gh, feat := mergedBranch(t)
	ghOnly := commitOnParent(t, gh, feat, "pushed straight to github")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/feature", ghOnly)

	if err := deleteBranch(context.Background(), gs, gh, "feature", feat, true); err == nil {
		t.Fatal("deleteBranch removed a github branch at an unchecked tip; want an error")
	}
	if !branchExists(t, gh, "feature") || !branchExists(t, gs, "feature") {
		t.Error("a side of feature was deleted after the lease refused; want both kept")
	}
}
