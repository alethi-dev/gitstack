package mirrorgit

import (
	"context"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// commitFiles writes a commit on parent whose tree is parent's tree with files
// set (path -> content), and returns its SHA.
func commitFiles(t *testing.T, bare, parent, msg string, files map[string]string) string {
	t.Helper()
	idx := filepath.Join(t.TempDir(), "index")
	run := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(), append(testGitIdentity, "GIT_INDEX_FILE="+idx)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "read-tree", parent)
	for p, c := range files {
		blob := run(c, "hash-object", "-w", "--stdin")
		run("", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+p)
	}
	tree := run("", "write-tree")
	return run("", "commit-tree", tree, "-p", parent, "-m", msg)
}

// squashRepos builds the shape a squash merge leaves behind: "feature" is two
// commits off base (x.txt written then extended, y.txt added), and main holds
// one squash commit carrying the same net change. The feature branch is on
// GitHub too. It returns the repos, base, and the squash commit.
func squashRepos(t *testing.T) (gs, gh, base, squash string) {
	t.Helper()
	gs, gh, root := pullRepos(t)
	base = commitFiles(t, gs, root, "base", map[string]string{"a.txt": "a\n", "x.txt": "one\n"})
	f1 := commitFiles(t, gs, base, "feature: part one", map[string]string{"x.txt": "one\ntwo\n"})
	f2 := commitFiles(t, gs, f1, "feature: part two", map[string]string{"x.txt": "one\ntwo\nthree\n", "y.txt": "y\n"})
	squash = commitFiles(t, gs, base, "feature (#1)", map[string]string{"x.txt": "one\ntwo\nthree\n", "y.txt": "y\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", squash)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", f2)
	mustGit(t, "", "--git-dir", gs, "push", "--force", gh, "refs/heads/main:refs/heads/main", "refs/heads/feature:refs/heads/feature")
	return gs, gh, base, squash
}

// advanceMain moves main in the GitStack bare past its current tip.
func advanceMain(t *testing.T, gs, msg string, files map[string]string) string {
	t.Helper()
	next := commitFiles(t, gs, localTip(t, gs, "main"), msg, files)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", next)
	return next
}

func TestPruneDeletesSquashMergedBranch(t *testing.T) {
	gs, gh, _, squash := squashRepos(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a := pruneActionFor(rep, "feature")
	if a.Action != PruneDeleted || !a.Merged || a.MergedBy != MergedByContent || a.LandedAt != squash {
		t.Fatalf("feature = %+v; want deleted, merged by content, landed at %s", a, squash)
	}
	if branchExists(t, gs, "feature") || branchExists(t, gh, "feature") {
		t.Error("squash-merged feature still exists; want deleted on both sides")
	}
}

// The main case: a multi-commit branch squash-merged, then main moved on with
// unrelated work. Merging the branch into main's tip changes nothing.
func TestPruneDeletesSquashMergedBranchAfterMainMovedOn(t *testing.T) {
	gs, gh, _, squash := squashRepos(t)
	advanceMain(t, gs, "unrelated", map[string]string{"z.txt": "z\n"})
	advanceMain(t, gs, "unrelated, same file", map[string]string{"a.txt": "a\nmore\n"})

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneDeleted || a.MergedBy != MergedByContent || a.LandedAt != squash {
		t.Fatalf("feature = %+v; want deleted, merged by content, landed at %s", a, squash)
	}
	if branchExists(t, gs, "feature") {
		t.Error("squash-merged feature still exists; want deleted")
	}
}

// After the land, main reworked the lines the branch changed, so merging the
// branch into main's tip conflicts. The branch still landed: main at the
// squash commit held every change it makes.
func TestPruneDeletesSquashMergedBranchAfterMainReworkedIt(t *testing.T) {
	gs, gh, _, squash := squashRepos(t)
	advanceMain(t, gs, "rework", map[string]string{"x.txt": "one\nTWO\nthree\nfour\n"})
	advanceMain(t, gs, "unrelated", map[string]string{"z.txt": "z\n"})

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneDeleted || a.LandedAt != squash {
		t.Fatalf("feature = %+v; want deleted, landed at %s", a, squash)
	}
}

func TestPruneKeepsBranchWithUnlandedChange(t *testing.T) {
	gs, gh, _, _ := squashRepos(t)
	extra := commitFiles(t, gs, localTip(t, gs, "feature"), "feature: after the land", map[string]string{"w.txt": "w\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", extra)
	advanceMain(t, gs, "unrelated", map[string]string{"z.txt": "z\n"})

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptNotMerged || a.Merged {
		t.Fatalf("feature = %+v; want %q", a, PruneKeptNotMerged)
	}
	if !branchExists(t, gs, "feature") {
		t.Error("feature with an unlanded change was deleted")
	}
}

// A branch squashed with only part of its change (a reviewer dropped a file)
// has not landed.
func TestPruneKeepsPartiallyLandedBranch(t *testing.T) {
	gs, gh, root := pullRepos(t)
	base := commitFiles(t, gs, root, "base", map[string]string{"a.txt": "a\n"})
	feat := commitFiles(t, gs, base, "feature", map[string]string{"x.txt": "x\n", "y.txt": "y\n"})
	partial := commitFiles(t, gs, base, "feature, x only (#1)", map[string]string{"x.txt": "x\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", partial)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", feat)

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptNotMerged {
		t.Fatalf("feature = %+v; want %q", a, PruneKeptNotMerged)
	}
}

func TestPruneKeepsConflictingBranch(t *testing.T) {
	gs, gh, root := pullRepos(t)
	base := commitFiles(t, gs, root, "base", map[string]string{"a.txt": "a\n"})
	mainTip := commitFiles(t, gs, base, "main edit", map[string]string{"a.txt": "main\n"})
	feat := commitFiles(t, gs, base, "feature edit", map[string]string{"a.txt": "feature\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", mainTip)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", feat)

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptNotMerged {
		t.Fatalf("feature = %+v; want %q", a, PruneKeptNotMerged)
	}
}

func TestPruneKeepsProtectedSquashMergedBranch(t *testing.T) {
	gs, gh, _, _ := squashRepos(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{
		Protected: func(b string) bool { return b == "feature" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptProtected {
		t.Fatalf("feature = %+v; want %q", a, PruneKeptProtected)
	}
	if !branchExists(t, gs, "feature") {
		t.Error("protected feature was deleted")
	}
}

// The dry-run plan must name exactly the branches the real run deletes.
func TestPruneDryRunPredictsSquashDeletions(t *testing.T) {
	gs, gh, _, _ := squashRepos(t)
	advanceMain(t, gs, "rework", map[string]string{"x.txt": "one\nTWO\nthree\n"})
	keep := commitFiles(t, gs, localTip(t, gs, "main"), "unlanded", map[string]string{"k.txt": "k\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/unlanded", keep)
	sibling := commitFiles(t, gs, localTip(t, gs, "feature"), "sibling", map[string]string{"s.txt": "s\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/sibling", sibling)

	plan, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"feature", "unlanded", "sibling"} {
		if !branchExists(t, gs, b) {
			t.Fatalf("dry-run deleted %s", b)
		}
	}
	got, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.Actions, got.Actions) {
		t.Fatalf("dry-run plan differs from the real run:\nplan: %+v\nrun:  %+v", plan.Actions, got.Actions)
	}
	if a := pruneActionFor(got, "feature"); a.Action != PruneDeleted {
		t.Fatalf("feature = %+v; want %q", a, PruneDeleted)
	}
	for _, b := range []string{"unlanded", "sibling"} {
		if a := pruneActionFor(got, b); a.Action != PruneKeptNotMerged {
			t.Fatalf("%s = %+v; want %q", b, a, PruneKeptNotMerged)
		}
	}
}

// staleCopyRepos builds the shape a mirror that missed a PR's last push leaves
// behind: GitHub's PR #7 head is "feature" plus a commit that reworks the
// feature's own lines, main squash-merged that head and moved on, and the
// GitStack bare still holds "feature" at the earlier tip (deleted on GitHub).
// It returns the repos, the stale tip, and the squash commit.
func staleCopyRepos(t *testing.T) (gs, gh, stale, squash string) {
	t.Helper()
	gs, gh, root := pullRepos(t)
	base := commitFiles(t, gs, root, "base", map[string]string{"a.txt": "a\n", "x.txt": "one\n"})
	stale = commitFiles(t, gs, base, "feature: first cut", map[string]string{"x.txt": "one\ntwo\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", stale)
	mustGit(t, "", "--git-dir", gs, "push", gh, "refs/heads/feature:refs/pull/7/head")
	// The review fixes exist only on GitHub: the GitStack bare never got
	// them, so the check has to fetch the PR head.
	head := commitFiles(t, gh, stale, "feature: review fixes", map[string]string{"x.txt": "one\nTWO\n", "y.txt": "y\n"})
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/pull/7/head", head)
	squash = commitFiles(t, gs, base, "feature (#7)", map[string]string{"x.txt": "one\nTWO\n", "y.txt": "y\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", squash)
	advanceMain(t, gs, "unrelated", map[string]string{"z.txt": "z\n"})
	return gs, gh, stale, squash
}

// A stale copy of a merged PR's branch has not landed by content (the PR's
// later commits reworked its lines), but it is a prefix of a PR head that
// did land, so it goes.
func TestPruneDeletesStaleCopyOfMergedPullRequest(t *testing.T) {
	gs, gh, _, squash := staleCopyRepos(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{
		MergedPullRequests: map[string][]int{"feature": {7}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := pruneActionFor(rep, "feature")
	if a.Action != PruneDeletedLocal || a.MergedBy != MergedByPullRequest || a.PullRequest != 7 || a.LandedAt != squash {
		t.Fatalf("feature = %+v; want deleted-local, merged by pull request #7, landed at %s", a, squash)
	}
	if branchExists(t, gs, "feature") {
		t.Error("stale copy still exists; want deleted")
	}
	if out := gitCapture(t, gs, "for-each-ref", "refs/gitstack/"); strings.TrimSpace(out) != "" {
		t.Errorf("prune left fetched PR refs behind:\n%s", out)
	}
}

func TestPruneKeepsStaleCopyWithoutMergedPullRequest(t *testing.T) {
	gs, gh, _, _ := staleCopyRepos(t)
	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptNotMerged {
		t.Fatalf("feature = %+v; want %q", a, PruneKeptNotMerged)
	}
}

// A branch with work past the merged PR's head (or on another line entirely)
// is not a prefix of it and must survive.
func TestPruneKeepsBranchNotPrefixOfMergedPullRequest(t *testing.T) {
	gs, gh, stale, _ := staleCopyRepos(t)
	extra := commitFiles(t, gs, stale, "feature: more work", map[string]string{"w.txt": "w\n"})
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/feature", extra)

	rep, err := PruneMerged(context.Background(), gs, gh, "main", PruneOptions{
		MergedPullRequests: map[string][]int{"feature": {7}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := pruneActionFor(rep, "feature"); a.Action != PruneKeptNotMerged {
		t.Fatalf("feature = %+v; want %q", a, PruneKeptNotMerged)
	}
	if !branchExists(t, gs, "feature") {
		t.Error("feature with work past the PR head was deleted")
	}
}
