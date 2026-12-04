package trunk

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, wd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, wd, name, content, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wd, "add", name)
	runGit(t, wd, "commit", "-q", "-m", msg)
	return runGit(t, wd, "rev-parse", "HEAD")
}

// setupRepo creates a repo on main with one seed commit and returns its dir.
func setupRepo(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	runGit(t, wd, "init", "-q", "-b", "main")
	commitFile(t, wd, "f.txt", "one\n", "seed")
	return wd
}

func TestFetchUpdatesRemoteTrackingAfterForcedRewind(t *testing.T) {
	wd := setupRepo(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	runGit(t, wd, "init", "--bare", origin)
	runGit(t, wd, "remote", "add", "origin", origin)
	original := runGit(t, wd, "rev-parse", "main")
	runGit(t, wd, "push", "origin", "main")
	advanced := commitFile(t, wd, "advanced.txt", "advanced\n", "advance")
	runGit(t, wd, "push", "origin", "main")
	if err := Fetch(context.Background(), wd, "origin", "main"); err != nil {
		t.Fatalf("Fetch advance: %v", err)
	}
	if got := runGit(t, wd, "rev-parse", "refs/remotes/origin/main"); got != advanced {
		t.Fatalf("remote tracking tip = %s; want advanced %s", got, advanced)
	}
	runGit(t, wd, "push", "--force", "origin", original+":refs/heads/main")
	if err := Fetch(context.Background(), wd, "origin", "main"); err != nil {
		t.Fatalf("Fetch forced rewind: %v", err)
	}
	if got := runGit(t, wd, "rev-parse", "refs/remotes/origin/main"); got != original {
		t.Fatalf("remote tracking tip = %s; want rewritten %s", got, original)
	}
}

// Squash-land with an unmoved base: the merge-tree fast path answers, even
// for a multi-commit branch whose combined patch matches no single commit.
func TestChangesLandedSquash(t *testing.T) {
	wd := setupRepo(t)
	seed := runGit(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "a.txt", "a\n", "add a")
	commitFile(t, wd, "b.txt", "b\n", "add b")
	featTree := runGit(t, wd, "rev-parse", "feature^{tree}")
	runGit(t, wd, "checkout", "-q", "main")
	squash := runGit(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land feature")
	runGit(t, wd, "update-ref", "refs/heads/main", squash)

	if !ChangesLanded(context.Background(), wd, "feature", "refs/heads/main") {
		t.Fatal("squash-landed branch with unmoved base reported not landed")
	}
}

// The base moves past the land with a rework of the same line: merge-tree
// conflicts, but every branch commit has a patch-equivalent upstream, so the
// cherry fallback still reports landed.
func TestChangesLandedAfterBaseMovesOn(t *testing.T) {
	wd := setupRepo(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	fix := commitFile(t, wd, "f.txt", "two\n", "fix f")
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "cherry-pick", fix)                 // the land: same patch, new SHA
	commitFile(t, wd, "f.txt", "three\n", "rework f") // base moves on

	if !ChangesLanded(context.Background(), wd, "feature", "refs/heads/main") {
		t.Fatal("landed branch reported not landed after the base moved on")
	}
}

// A branch with a commit whose patch never landed must stay refused, moved
// base or not.
func TestChangesLandedRefusesUnlanded(t *testing.T) {
	wd := setupRepo(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	fix := commitFile(t, wd, "f.txt", "two\n", "fix f")
	commitFile(t, wd, "unlanded.txt", "u\n", "unlanded work")
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "cherry-pick", fix)
	commitFile(t, wd, "f.txt", "three\n", "rework f")

	if ChangesLanded(context.Background(), wd, "feature", "refs/heads/main") {
		t.Fatal("branch with unlanded commit reported landed")
	}
}

// A multi-commit branch squashed into ONE land commit and then overtaken by a
// conflicting rework is beyond both checks: merge-tree conflicts and no single
// commit matches the combined patch. Pin the safe default: not landed.
func TestChangesLandedMultiCommitSquashAfterBaseMovesOn(t *testing.T) {
	wd := setupRepo(t)
	seed := runGit(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "a.txt", "a\n", "add a")
	commitFile(t, wd, "b.txt", "b\n", "add b")
	featTree := runGit(t, wd, "rev-parse", "feature^{tree}")
	runGit(t, wd, "checkout", "-q", "main")
	squash := runGit(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land feature")
	runGit(t, wd, "reset", "-q", "--hard", squash)
	commitFile(t, wd, "a.txt", "changed\n", "rework a") // base moves on

	if ChangesLanded(context.Background(), wd, "feature", "refs/heads/main") {
		t.Fatal("multi-commit squash past a moved base must stay refused")
	}
}

// A merge can carry resolution content that `git cherry` does not report.
// Here both non-merge commits have patch-equivalents on main, but the merge's
// r=1 resolution never landed and conflicts with main's later r=2. The
// merge-tree proof therefore fails, and the cherry fallback must not erase
// the unlanded merge delta.
func TestChangesLandedRefusesUnlandedMergeResolution(t *testing.T) {
	wd := setupRepo(t)
	seed := runGit(t, wd, "rev-parse", "HEAD")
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

	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "reset", "-q", "--hard", a)
	runGit(t, wd, "cherry-pick", b)
	commitFile(t, wd, "r.txt", "2\n", "rework resolution")

	if got := runGit(t, wd, "cherry", "main", "feature"); strings.Contains(got, "+") {
		t.Fatalf("test setup must pin git cherry omitting the merge delta; got:\n%s", got)
	}
	if _, err := mergeTree(context.Background(), wd, "refs/heads/main", "refs/heads/feature"); err == nil {
		t.Fatal("test setup must make the merge-tree proof fail")
	}
	if ChangesLanded(context.Background(), wd, "feature", "refs/heads/main") {
		t.Fatal("branch with an unlanded merge-resolution delta reported landed")
	}
}

// setupRetargetRepo builds a stack retargeted from main to a release branch
// before it was rebased: release forked from the seed and has its own fix
// (origin/release), main moved on past the cut with MAIN_ONLY.md
// (origin/main), and feature sits on that main commit with two commits of
// its own. It returns the workdir, the seed, and the main-only commit.
func setupRetargetRepo(t *testing.T) (wd, cut, mainOnly string) {
	t.Helper()
	wd = setupRepo(t)
	cut = runGit(t, wd, "rev-parse", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "release")
	commitFile(t, wd, "rel.txt", "rel\n", "release-only fix")
	runGit(t, wd, "update-ref", "refs/remotes/origin/release", "HEAD")
	runGit(t, wd, "checkout", "-q", "main")
	mainOnly = commitFile(t, wd, "MAIN_ONLY.md", "main\n", "main-only")
	runGit(t, wd, "update-ref", "refs/remotes/origin/main", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "one.txt", "one\n", "rt: one")
	commitFile(t, wd, "two.txt", "two\n", "rt: two")
	return wd, cut, mainOnly
}

func TestForkPoint(t *testing.T) {
	ctx := context.Background()
	wd, cut, mainOnly := setupRetargetRepo(t)
	for _, tc := range []struct {
		name     string
		forkRefs []string
		want     string
	}{
		{"base only", nil, cut},
		{"trunk is closer", []string{"refs/remotes/origin/main"}, mainOnly},
		{"missing ref skipped", []string{"refs/remotes/origin/gone", "refs/remotes/origin/main"}, mainOnly},
		{"base itself", []string{"refs/remotes/origin/release"}, cut},
	} {
		got, err := ForkPoint(ctx, wd, "refs/heads/feature", "refs/remotes/origin/release", tc.forkRefs...)
		if err != nil || got != tc.want {
			t.Errorf("%s: ForkPoint = %s, %v; want %s", tc.name, got, err, tc.want)
		}
	}
}

// A stack retargeted to release while still on main, then squash-landed
// into release: only its own two commits are on release, main's commit is
// not. ChangesLanded counts main's commit against the stack; with origin/main
// as a fork ref, StackChangesLanded judges only the stack's own commits.
func TestStackChangesLandedRetargetedStack(t *testing.T) {
	ctx := context.Background()
	wd, _, _ := setupRetargetRepo(t)
	runGit(t, wd, "checkout", "-q", "release")
	for name, body := range map[string]string{"one.txt": "one\n", "two.txt": "two\n"} {
		if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, wd, "add", "one.txt", "two.txt")
	runGit(t, wd, "commit", "-q", "-m", "land rt: one + rt: two")
	runGit(t, wd, "update-ref", "refs/remotes/origin/release", "HEAD")
	runGit(t, wd, "checkout", "-q", "feature")

	const rel, trunkRef = "refs/remotes/origin/release", "refs/remotes/origin/main"
	if ChangesLanded(ctx, wd, "feature", rel) {
		t.Fatal("test setup: ChangesLanded must count main's commit against the stack")
	}
	if !StackChangesLanded(ctx, wd, "feature", rel, trunkRef) {
		t.Error("landed stack on main reported unlanded against release")
	}
	if StackChangesLanded(ctx, wd, "feature", rel) {
		t.Error("without the trunk fork ref, main's commit must still count")
	}

	commitFile(t, wd, "three.txt", "three\n", "unlanded local work")
	if StackChangesLanded(ctx, wd, "feature", rel, trunkRef) {
		t.Error("an unlanded commit above the fork reported landed")
	}
}

// The patch-identity fallback lists only the stack's own commits: once
// release reworks the landed file, the merge-tree check conflicts, and
// `git cherry` without the fork limit would count main's commit as unlanded.
func TestStackChangesLandedCherryFallbackUsesFork(t *testing.T) {
	ctx := context.Background()
	wd, _, _ := setupRetargetRepo(t)
	runGit(t, wd, "checkout", "-q", "release")
	runGit(t, wd, "cherry-pick", "feature~1", "feature")
	commitFile(t, wd, "one.txt", "one\nreworked\n", "rework one")
	runGit(t, wd, "update-ref", "refs/remotes/origin/release", "HEAD")
	runGit(t, wd, "checkout", "-q", "feature")

	const rel, trunkRef = "refs/remotes/origin/release", "refs/remotes/origin/main"
	fork, err := ForkPoint(ctx, wd, "refs/heads/feature", rel, trunkRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mergeTreeFrom(ctx, wd, fork, rel, "refs/heads/feature"); err == nil {
		t.Fatal("test setup must make the merge-tree proof fail")
	}
	if !StackChangesLanded(ctx, wd, "feature", rel, trunkRef) {
		t.Error("cherry-picked stack reported unlanded")
	}
}

// For a stack on trunk, trunk as a fork ref changes nothing: the result is
// ChangesLanded's, landed or not.
func TestStackChangesLandedTrunkStackUnchanged(t *testing.T) {
	ctx := context.Background()
	wd := setupRepo(t)
	runGit(t, wd, "update-ref", "refs/remotes/origin/main", "HEAD")
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	commitFile(t, wd, "a.txt", "a\n", "add a")
	const trunkRef = "refs/remotes/origin/main"
	if StackChangesLanded(ctx, wd, "feature", trunkRef, trunkRef) {
		t.Error("unlanded trunk stack reported landed")
	}
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "cherry-pick", "feature")
	runGit(t, wd, "update-ref", trunkRef, "HEAD")
	if !StackChangesLanded(ctx, wd, "feature", trunkRef, trunkRef) {
		t.Error("landed trunk stack reported unlanded")
	}
}
