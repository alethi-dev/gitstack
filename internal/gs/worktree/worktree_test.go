package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/cleanup"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
)

func TestEnsureCleanWorktreePropagatesBookkeepingRootError(t *testing.T) {
	wd := bookkeepingRootFailureDir(t)
	if err := ensureCleanWorktree(context.Background(), wd); err == nil {
		t.Fatal("ensureCleanWorktree() error = nil, want root-resolution error")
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

func TestAddCreatesBranchWorktreeAndExcludeEntry(t *testing.T) {
	wd := setupOriginClone(t)
	trunkTip := gitOut(t, wd, "rev-parse", "refs/remotes/origin/main")
	runGit(t, wd, "checkout", "-q", "-b", "foreign-feature")
	commitFile(t, wd, "foreign.txt", "foreign\n", "foreign work")

	var out bytes.Buffer
	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Out: &out})
	if err != nil {
		t.Fatalf("Add: %v\n%s", err, out.String())
	}
	wt := filepath.Join(wd, ".worktrees", "feature")
	if got := gitOut(t, wt, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("worktree HEAD = %q; want feature", got)
	}
	if got := gitOut(t, wt, "rev-parse", "HEAD"); got != trunkTip {
		t.Fatalf("worktree tip = %s; want remote trunk %s", got, trunkTip)
	}
	// The ignore rule goes to the machine-local info/exclude, never to a
	// working-tree .gitignore (issue #166).
	ignore, rerr := os.ReadFile(filepath.Join(wd, ".git", "info", "exclude"))
	if rerr != nil || !strings.Contains(string(ignore), ".worktrees/") {
		t.Fatalf("info/exclude should ignore .worktrees/ (err=%v):\n%s", rerr, ignore)
	}
	if _, serr := os.Stat(filepath.Join(wd, ".gitignore")); !os.IsNotExist(serr) {
		t.Fatalf("Add must not write a working-tree .gitignore (stat err=%v)", serr)
	}
	if !strings.Contains(out.String(), wt) {
		t.Fatalf("output should name the worktree path:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "refs/remotes/origin/main") {
		t.Fatalf("output should name the selected base:\n%s", out.String())
	}
}

func TestAddFetchesRemoteTrunkBeforeCreatingBranch(t *testing.T) {
	wd := setupOriginClone(t)
	oldTip := gitOut(t, wd, "rev-parse", "refs/heads/main")
	newTree := gitOut(t, wd, "mktree")
	newTip := gitOut(t, wd, "commit-tree", newTree, "-m", "remote rewrite")
	runGit(t, wd, "push", "-q", "--force", "origin", newTip+":refs/heads/main")
	// Model another actor rewriting origin: keep our remote-tracking ref stale.
	runGit(t, wd, "update-ref", "refs/remotes/origin/main", oldTip)

	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	wt := filepath.Join(wd, ".worktrees", "feature")
	if got := gitOut(t, wt, "rev-parse", "HEAD"); got != newTip {
		t.Fatalf("worktree tip = %s; want freshly fetched tip %s", got, newTip)
	}
}

func TestAddUsesRemoteHEADDefaultBranch(t *testing.T) {
	wd := setupOriginClone(t)
	origin := gitOut(t, wd, "remote", "get-url", "origin")
	runGit(t, wd, "checkout", "-q", "-b", "stable")
	stableTip := commitFile(t, wd, "stable.txt", "stable\n", "stable trunk")
	runGit(t, wd, "push", "-q", "-u", "origin", "stable")
	runGitNoDir(t, "--git-dir="+origin, "symbolic-ref", "HEAD", "refs/heads/stable")
	runGit(t, wd, "checkout", "-q", "main")
	if got := gitOut(t, wd, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); got != "origin/main" {
		t.Fatalf("cached origin/HEAD = %q; test requires stale origin/main", got)
	}

	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	wt := filepath.Join(wd, ".worktrees", "feature")
	if got := gitOut(t, wt, "rev-parse", "HEAD"); got != stableTip {
		t.Fatalf("worktree tip = %s; want origin/HEAD stable tip %s", got, stableTip)
	}
}

func TestAddDiscoversRemoteDefaultWithoutCachedHEADOrLocalFallback(t *testing.T) {
	wd := setupOriginClone(t)
	origin := gitOut(t, wd, "remote", "get-url", "origin")
	runGit(t, wd, "checkout", "-q", "-b", "stable")
	stableTip := commitFile(t, wd, "stable.txt", "stable\n", "stable trunk")
	runGit(t, wd, "push", "-q", "origin", "stable")
	runGitNoDir(t, "--git-dir="+origin, "symbolic-ref", "HEAD", "refs/heads/stable")
	runGit(t, wd, "checkout", "-q", "main")
	runGit(t, wd, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")

	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	wt := filepath.Join(wd, ".worktrees", "feature")
	if got := gitOut(t, wt, "rev-parse", "HEAD"); got != stableTip {
		t.Fatalf("worktree tip = %s; want live remote default %s", got, stableTip)
	}
}

func TestAddRefusesRemoteWithoutHEADSymref(t *testing.T) {
	wd := setupOriginClone(t)
	origin := gitOut(t, wd, "remote", "get-url", "origin")
	tip := gitOut(t, wd, "rev-parse", "main")
	runGitNoDir(t, "--git-dir="+origin, "update-ref", "--no-deref", "HEAD", tip)

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "unable to discover origin default") || !strings.Contains(err.Error(), "use --base <ref>") {
		t.Fatalf("err = %v; want actionable origin-default discovery failure", err)
	}
	assertAddCreatedNothing(t, wd, "feature")
}

func TestAddFallsBackToLocalTrunkWithoutOrigin(t *testing.T) {
	wd := setupOriginClone(t)
	mainTip := gitOut(t, wd, "rev-parse", "refs/heads/main")
	runGit(t, wd, "remote", "remove", "origin")
	runGit(t, wd, "checkout", "-q", "-b", "foreign-feature")
	commitFile(t, wd, "foreign.txt", "foreign\n", "foreign work")

	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	wt := filepath.Join(wd, ".worktrees", "feature")
	if got := gitOut(t, wt, "rev-parse", "HEAD"); got != mainTip {
		t.Fatalf("worktree tip = %s; want local trunk %s", got, mainTip)
	}
}

func TestAddFetchFailureCreatesNothing(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "unable to discover origin default") || !strings.Contains(err.Error(), "use --base <ref>") {
		t.Fatalf("err = %v; want actionable origin-default discovery failure", err)
	}
	assertAddCreatedNothing(t, wd, "feature")
}

func TestParseRemoteDefault(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "valid", raw: "ref: refs/heads/stable\tHEAD\n0123456789abcdef\tHEAD\n", want: "stable"},
		{name: "missing", raw: "0123456789abcdef\tHEAD\n"},
		{name: "malformed", raw: "ref: refs/heads/main HEAD\n"},
		{name: "non-head", raw: "ref: refs/tags/v1\tHEAD\n"},
		{name: "conflicting", raw: "ref: refs/heads/main\tHEAD\nref: refs/heads/stable\tHEAD\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRemoteDefault(tt.raw)
			if tt.want == "" {
				if err == nil {
					t.Fatalf("parseRemoteDefault(%q) = %q, nil; want error", tt.raw, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("parseRemoteDefault(%q) = %q, %v; want %q", tt.raw, got, err, tt.want)
			}
		})
	}
}

func TestValidBranchRejectsInvalidRemoteName(t *testing.T) {
	wd := setupOriginClone(t)
	if validBranch(context.Background(), wd, "-invalid") {
		t.Fatal("validBranch accepted -invalid")
	}
}

func TestAddExplicitBase(t *testing.T) {
	for _, base := range []string{"main", "origin/main", "sha"} {
		t.Run(base, func(t *testing.T) {
			wd := setupOriginClone(t)
			want := gitOut(t, wd, "rev-parse", "main")
			value := base
			if base == "sha" {
				value = want
			}
			if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Base: value}); err != nil {
				t.Fatalf("Add --base %s: %v", value, err)
			}
			wt := filepath.Join(wd, ".worktrees", "feature")
			if got := gitOut(t, wt, "rev-parse", "HEAD"); got != want {
				t.Fatalf("worktree tip = %s; want explicit base %s", got, want)
			}
		})
	}
}

func TestAddInvalidBaseCreatesNothing(t *testing.T) {
	wd := setupOriginClone(t)
	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Base: "does-not-exist"})
	if err == nil || !strings.Contains(err.Error(), "invalid --base") {
		t.Fatalf("err = %v; want invalid --base", err)
	}
	if localBranchExists(t, wd, "feature") {
		t.Fatal("feature branch created for invalid base")
	}
	if _, statErr := os.Stat(filepath.Join(wd, ".worktrees", "feature")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path created for invalid base: %v", statErr)
	}
}

func TestAddUsesExistingBranch(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")

	var out bytes.Buffer
	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Out: &out}); err != nil {
		t.Fatalf("Add: %v\n%s", err, out.String())
	}
	wt := filepath.Join(wd, ".worktrees", "feature")
	if got := gitOut(t, wt, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("worktree HEAD = %q; want feature", got)
	}
}

func TestAddRejectsBaseForExistingBranch(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "feature")
	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Base: "main"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v; want existing branch --base refusal", err)
	}
	if _, statErr := os.Stat(filepath.Join(wd, ".worktrees", "feature")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path created despite refusal: %v", statErr)
	}
}

func TestAddFromLinkedWorktreeStillUsesPrimaryPathAndRemoteTrunk(t *testing.T) {
	wd := setupOriginClone(t)
	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "agent-a"}); err != nil {
		t.Fatalf("Add agent-a: %v", err)
	}
	agentA := filepath.Join(wd, ".worktrees", "agent-a")
	commitFile(t, agentA, "agent-a.txt", "agent a\n", "agent a work")
	trunkTip := gitOut(t, wd, "rev-parse", "refs/remotes/origin/main")

	if err := Add(context.Background(), AddOptions{Workdir: agentA, Branch: "agent-b"}); err != nil {
		t.Fatalf("Add agent-b from linked worktree: %v", err)
	}
	agentB := filepath.Join(wd, ".worktrees", "agent-b")
	if got := gitOut(t, agentB, "rev-parse", "HEAD"); got != trunkTip {
		t.Fatalf("agent-b tip = %s; want remote trunk %s", got, trunkTip)
	}
}

func TestAddExplicitPath(t *testing.T) {
	wd := setupOriginClone(t)
	dest := filepath.Join(t.TempDir(), "elsewhere")

	var out bytes.Buffer
	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Path: dest, Out: &out}); err != nil {
		t.Fatalf("Add: %v\n%s", err, out.String())
	}
	if got := gitOut(t, dest, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("worktree HEAD = %q; want feature", got)
	}
}

// --- new-branch creation is race-safe and artifact-free on failure (#205) --

func TestAddNewBranchRefusesOccupiedDestination(t *testing.T) {
	wd := setupOriginClone(t)
	wt := filepath.Join(wd, ".worktrees", "feature")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "keepme.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v; want occupied-destination refusal", err)
	}
	if localBranchExists(t, wd, "feature") {
		t.Fatal("feature branch created despite occupied destination")
	}
	if _, statErr := os.Stat(filepath.Join(wt, "keepme.txt")); statErr != nil {
		t.Fatalf("preexisting destination content was touched: %v", statErr)
	}
}

// A repo can commit .worktrees (or a folder inside it) as a symlink. gs
// worktree add must refuse rather than create the worktree wherever the
// link points.
func TestAddRefusesSymlinkedWorktreesFolder(t *testing.T) {
	for name, link := range map[string]string{
		"folder":     ".worktrees",
		"sub-folder": filepath.Join(".worktrees", "team"),
	} {
		t.Run(name, func(t *testing.T) {
			wd := setupOriginClone(t)
			outside := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(filepath.Join(wd, link)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(wd, link)); err != nil {
				t.Fatal(err)
			}
			err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "team/feature"})
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("err = %v; want a symlink refusal", err)
			}
			if localBranchExists(t, wd, "team/feature") {
				t.Fatal("branch created despite the refusal")
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("Add wrote %d entries through the symlink", len(entries))
			}
		})
	}
}

// The symlink check holds when the destination is spelled through another
// path to the primary checkout (a symlinked cwd, /tmp on macOS), not only
// through the resolved path git prints.
func TestAddRefusesSymlinkedWorktreesViaSymlinkedPath(t *testing.T) {
	for name, opts := range map[string]func(wd, alias string) AddOptions{
		"relative": func(wd, alias string) AddOptions {
			return AddOptions{Workdir: alias, Branch: "feat", Path: filepath.Join(".worktrees", "feat")}
		},
		"absolute": func(wd, alias string) AddOptions {
			return AddOptions{Workdir: wd, Branch: "feat", Path: filepath.Join(alias, ".worktrees", "feat")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			wd := setupOriginClone(t)
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(wd, ".worktrees")); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "alias")
			if err := os.Symlink(wd, alias); err != nil {
				t.Fatal(err)
			}
			err := Add(context.Background(), opts(wd, alias))
			if err == nil || !strings.Contains(err.Error(), "is a symlink") {
				t.Fatalf("err = %v; want a symlink refusal", err)
			}
			if _, err := os.Lstat(filepath.Join(outside, "feat")); !os.IsNotExist(err) {
				t.Fatalf("Add created %s through the symlink (stat err=%v)", filepath.Join(outside, "feat"), err)
			}
		})
	}
}

// A .worktrees that links back to the primary checkout is still a symlink
// on the path, even though it resolves to the primary itself.
func TestAddRefusesWorktreesSymlinkedToPrimary(t *testing.T) {
	wd := setupOriginClone(t)
	if err := os.Symlink(".", filepath.Join(wd, ".worktrees")); err != nil {
		t.Fatal(err)
	}
	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feat"})
	if err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("err = %v; want a symlink refusal", err)
	}
	if _, err := os.Lstat(filepath.Join(wd, "feat")); !os.IsNotExist(err) {
		t.Fatalf("Add created %s through the symlink (stat err=%v)", filepath.Join(wd, "feat"), err)
	}
}

func TestAddNewBranchInvalidNameCreatesNothing(t *testing.T) {
	wd := setupOriginClone(t)
	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "-bad"})
	if err == nil || !strings.Contains(err.Error(), "invalid branch name") {
		t.Fatalf("err = %v; want invalid branch name refusal", err)
	}
	assertAddCreatedNothing(t, wd, "-bad")
}

func TestAddNewBranchEnsureExcludedFailureCreatesNothing(t *testing.T) {
	wd := setupOriginClone(t)
	infoPath := filepath.Join(wd, ".git", "info")
	if err := os.RemoveAll(infoPath); err != nil {
		t.Fatal(err)
	}
	// A non-directory in place of .git/info makes EnsureExcluded's read of
	// info/exclude fail deterministically, without relying on OS-specific
	// permission semantics.
	if err := os.WriteFile(infoPath, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "exclude") {
		t.Fatalf("err = %v; want EnsureExcluded failure", err)
	}
	assertAddCreatedNothing(t, wd, "feature")
}

// TestAddNewBranchSmudgeFailureLeavesNoOrphan reproduces the exact failure
// mode from issue #205: a checkout-time smudge-filter error must not leave
// refs/heads/<branch> behind, even though it happens well after the branch
// would have been created under the old `git worktree add -b` sequencing.
func TestAddNewBranchSmudgeFailureLeavesNoOrphan(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "config", "filter.failfilter.clean", "cat")
	runGit(t, wd, "config", "filter.failfilter.smudge", "false")
	runGit(t, wd, "config", "filter.failfilter.required", "true")
	if err := os.WriteFile(filepath.Join(wd, ".gitattributes"), []byte("bad.txt filter=failfilter\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wd, "add", ".gitattributes")
	runGit(t, wd, "commit", "-q", "-m", "attr")
	badTip := commitFile(t, wd, "bad.txt", "hello\n", "add bad.txt")

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature", Base: badTip})
	if err == nil || !strings.Contains(err.Error(), "smudge filter") {
		t.Fatalf("err = %v; want smudge-filter checkout failure", err)
	}
	if localBranchExists(t, wd, "feature") {
		t.Fatal("orphan branch left behind after smudge failure")
	}
	if _, statErr := os.Stat(filepath.Join(wd, ".worktrees", "feature")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path left behind after smudge failure: %v", statErr)
	}
	if out := gitOut(t, wd, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 1 {
		t.Fatalf("stale worktree registration left behind:\n%s", out)
	}
}

// TestAddNewBranchSymbolicRefFailureRemovesDetachedWorktree injects a
// failure right after the detached worktree is created (before the branch
// exists at all), covering the step of the sequence a smudge failure can't
// reach on its own.
func TestAddNewBranchSymbolicRefFailureRemovesDetachedWorktree(t *testing.T) {
	wd := setupOriginClone(t)
	t.Setenv("PATH", failingGitPath(t, "symbolic-ref"))

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "symbolic-ref") {
		t.Fatalf("err = %v; want injected symbolic-ref failure", err)
	}
	if localBranchExists(t, wd, "feature") {
		t.Fatal("orphan branch left behind after symbolic-ref failure")
	}
	out := gitOut(t, wd, "worktree", "list", "--porcelain")
	if strings.Contains(out, "feature") || strings.Count(out, "worktree ") != 1 {
		t.Fatalf("owned worktree not cleaned up after symbolic-ref failure:\n%s", out)
	}
	if _, statErr := os.Stat(filepath.Join(wd, ".worktrees", "feature")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path left behind after symbolic-ref failure: %v", statErr)
	}
}

// TestAddNewBranchConcurrentCreatorWinsRaceKeepsWinnersBranch reproduces the
// compare-and-swap losing to a concurrent direct branch creator: our own
// `update-ref` fires only after a racing `git branch` already won, exactly
// as it would if another process created refs/heads/<branch> between our
// branchExists check and our own update-ref call. The winner's branch (and
// the primary worktree's HEAD) must come through untouched.
func TestAddNewBranchConcurrentCreatorWinsRaceKeepsWinnersBranch(t *testing.T) {
	wd := setupOriginClone(t)
	base := gitOut(t, wd, "rev-parse", "refs/heads/main")
	t.Setenv("PATH", racingGitPath(t, wd, "racer"))

	err := Add(context.Background(), AddOptions{Workdir: wd, Branch: "racer"})
	if err == nil || !strings.Contains(err.Error(), "update-ref") {
		t.Fatalf("err = %v; want update-ref CAS failure", err)
	}
	if got := gitOut(t, wd, "rev-parse", "refs/heads/racer"); got != base {
		t.Fatalf("concurrent winner's branch was overwritten: got %s want %s", got, base)
	}
	out := gitOut(t, wd, "worktree", "list", "--porcelain")
	if strings.Count(out, "worktree ") != 1 {
		t.Fatalf("owned worktree not cleaned up after CAS loss:\n%s", out)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--short", "HEAD"); got != "main" {
		t.Fatalf("primary checkout HEAD disturbed by CAS loss cleanup: %s", got)
	}
}

// TestAddNewBranchWorktreePathRaceLoserDoesNotDeleteWinnersWorktree
// reproduces two `gs worktree add` invocations racing for the same
// destination path (the same default path from a shared branch name, or two
// invocations passed the same explicit --path): both can pass the caller's
// preflight existence check before either has created anything, so the
// second invocation's own `git worktree add --detach` fails against a path
// the first invocation already fully populated. The loser's failure cleanup
// must recognize it never owned that path and leave the winner's worktree,
// branch, and registration completely untouched.
func TestAddNewBranchWorktreePathRaceLoserDoesNotDeleteWinnersWorktree(t *testing.T) {
	wd := setupOriginClone(t)
	base := gitOut(t, wd, "rev-parse", "refs/heads/main")
	path := filepath.Join(wd, ".worktrees", "shared")

	// Winner: a real, fully-created worktree+branch at path, standing in for
	// a concurrent invocation that reached this exact destination first.
	if err := addNewBranchWorktree(context.Background(), wd, path, "winner", base); err != nil {
		t.Fatalf("winner setup failed: %v", err)
	}

	// Loser targets the identical path with a different branch, exactly as
	// if it raced past the caller's existence check before the winner
	// created anything and only found out here.
	err := addNewBranchWorktree(context.Background(), wd, path, "loser", base)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v; want occupied-destination refusal", err)
	}
	if localBranchExists(t, wd, "loser") {
		t.Fatal("loser's branch should never have been created")
	}

	// The winner's branch and worktree must survive completely untouched.
	if got := gitOut(t, wd, "rev-parse", "refs/heads/winner"); got != base {
		t.Fatalf("winner's branch was disturbed by loser's failed attempt: got %s want %s", got, base)
	}
	out := gitOut(t, wd, "worktree", "list", "--porcelain")
	if !strings.Contains(out, path) {
		t.Fatalf("winner's worktree registration was deleted by loser's cleanup:\n%s", out)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("winner's worktree directory was deleted by loser's cleanup: %v", statErr)
	}
}

// failingGitPath returns a PATH entry whose `git` forwards every command to
// the real git except one whose argument list contains trigger verbatim,
// which it fails outright. Used to inject a failure at one specific step of
// Add's sequence while every other git invocation behaves normally.
func failingGitPath(t *testing.T, trigger string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = \"" + trigger + "\" ]; then\n" +
		"    echo \"fake-git-failure: " + trigger + "\" >&2\n" +
		"    exit 1\n" +
		"  fi\n" +
		"done\n" +
		"exec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// racingGitPath returns a PATH entry whose `git` forwards every command to
// the real git, except that immediately before forwarding the invocation-
// owned `update-ref refs/heads/<branch>` CAS it first creates that same
// branch directly against wd's HEAD, deterministically reproducing a
// concurrent direct creator winning the race right before our CAS lands.
func racingGitPath(t *testing.T, wd, branch string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"case \" $* \" in\n" +
		"  *\" update-ref refs/heads/" + branch + " \"*)\n" +
		"    \"" + realGit + "\" -C \"" + wd + "\" branch " + branch + " HEAD >/dev/null 2>&1\n" +
		"    ;;\n" +
		"esac\n" +
		"exec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestRemoveLandedBranch removes a worktree whose branch was squash-landed:
// the commit SHAs are not ancestors of main (git branch --merged would call
// this unsafe) but the content is upstream, so removal is safe and the
// branch is cleaned up too.
func TestRemoveLandedBranch(t *testing.T) {
	wd := setupOriginClone(t)
	seed := gitOut(t, wd, "rev-parse", "HEAD")
	mustAdd(t, wd, "feature")
	wt := filepath.Join(wd, ".worktrees", "feature")
	commitFile(t, wt, "feat.txt", "feature\n", "feature work")
	featTree := gitOut(t, wt, "rev-parse", "HEAD^{tree}")
	squash := gitOut(t, wd, "commit-tree", featTree, "-p", seed, "-m", "squash: land feature")
	runGit(t, wd, "push", "-q", "-f", "origin", squash+":refs/heads/main")

	var out bytes.Buffer
	err := remove(context.Background(), RemoveOptions{Workdir: wd, Target: "feature", Out: &out}, cleanup.Run)
	if err != nil {
		t.Fatalf("Remove: %v\n%s", err, out.String())
	}
	if _, serr := os.Stat(wt); !os.IsNotExist(serr) {
		t.Fatalf("worktree dir still exists at %s", wt)
	}
	if localBranchExists(t, wd, "feature") {
		t.Fatal("feature branch still exists")
	}
}

func TestRemoveRefusesUnlandedCommitsThenForceKeepsBranch(t *testing.T) {
	wd := setupOriginClone(t)
	mustAdd(t, wd, "feature")
	wt := filepath.Join(wd, ".worktrees", "feature")
	commitFile(t, wt, "unlanded.txt", "unlanded\n", "unlanded work")

	var out bytes.Buffer
	err := remove(context.Background(), RemoveOptions{Workdir: wd, Target: "feature", Out: &out}, cleanup.Run)
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v; want refusal offering --force", err)
	}
	if _, serr := os.Stat(wt); serr != nil {
		t.Fatalf("worktree should be intact after refusal: %v", serr)
	}

	out.Reset()
	err = remove(context.Background(), RemoveOptions{Workdir: wd, Target: "feature", Force: true, Out: &out}, cleanup.Run)
	if err != nil {
		t.Fatalf("Remove --force: %v\n%s", err, out.String())
	}
	if _, serr := os.Stat(wt); !os.IsNotExist(serr) {
		t.Fatal("worktree dir still exists after --force")
	}
	if !localBranchExists(t, wd, "feature") {
		t.Fatal("--force with unlanded commits must keep the branch")
	}
	if !strings.Contains(out.String(), "kept branch feature") {
		t.Fatalf("output should say the branch was kept:\n%s", out.String())
	}
}

func TestRemoveRefusesDirtyWorktree(t *testing.T) {
	wd := setupOriginClone(t)
	mustAdd(t, wd, "feature")
	wt := filepath.Join(wd, ".worktrees", "feature")
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := remove(context.Background(), RemoveOptions{Workdir: wd, Target: "feature", Out: &out}, cleanup.Run)
	if err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("err = %v; want dirty-worktree refusal", err)
	}
	if err = remove(context.Background(), RemoveOptions{Workdir: wd, Target: "feature", Force: true, Out: &out}, cleanup.Run); err != nil {
		t.Fatalf("Remove --force on dirty worktree: %v\n%s", err, out.String())
	}
}

func TestRemoveByPath(t *testing.T) {
	wd := setupOriginClone(t)
	mustAdd(t, wd, "feature")
	wt := filepath.Join(wd, ".worktrees", "feature")

	var out bytes.Buffer
	if err := remove(context.Background(), RemoveOptions{Workdir: wd, Target: wt, Out: &out}, cleanup.Run); err != nil {
		t.Fatalf("Remove by path: %v\n%s", err, out.String())
	}
	if _, serr := os.Stat(wt); !os.IsNotExist(serr) {
		t.Fatal("worktree dir still exists")
	}
}

func TestRemoveRefusesPrimaryWorktree(t *testing.T) {
	wd := setupOriginClone(t)
	var out bytes.Buffer
	err := remove(context.Background(), RemoveOptions{Workdir: wd, Target: "main", Out: &out}, cleanup.Run)
	if err == nil || !strings.Contains(err.Error(), "primary") {
		t.Fatalf("err = %v; want primary-worktree refusal", err)
	}
}

// --- test fixtures (same local-bare-origin pattern as internal/gs/cleanup) --

func mustAdd(t *testing.T, wd, branch string) {
	t.Helper()
	var out bytes.Buffer
	if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: branch, Out: &out}); err != nil {
		t.Fatalf("Add %s: %v\n%s", branch, err, out.String())
	}
}

func setupOriginClone(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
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
	return work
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

func localBranchExists(t *testing.T, wd, branch string) bool {
	t.Helper()
	return exec.Command("git", "-C", wd, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

func assertAddCreatedNothing(t *testing.T, wd, branch string) {
	t.Helper()
	if localBranchExists(t, wd, branch) {
		t.Fatalf("%s branch created after refusal", branch)
	}
	if _, err := os.Stat(filepath.Join(wd, ".worktrees", branch)); !os.IsNotExist(err) {
		t.Fatalf("worktree path created after refusal: %v", err)
	}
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

// TestAddRecordsStackBaseOnlyForBranches pins which --base values make the
// new branch's stack land somewhere other than trunk: a non-trunk branch
// (local or origin/), never HEAD, origin/HEAD, trunk, or a commit id. A new
// branch without one drops a stale entry for its name.
func TestAddRecordsStackBaseOnlyForBranches(t *testing.T) {
	wd := setupOriginClone(t)
	runGit(t, wd, "branch", "release/1.x")
	runGit(t, wd, "push", "-q", "origin", "release/1.x")
	runGit(t, wd, "fetch", "-q", "origin")
	sha := gitOut(t, wd, "rev-parse", "main")
	for i, tc := range []struct{ base, want string }{
		{"origin/release/1.x", "release/1.x"},
		{"release/1.x", "release/1.x"},
		{"HEAD", ""},
		{"origin/HEAD", ""},
		{"main", ""},
		{"origin/main", ""},
		{sha, ""},
	} {
		branch := fmt.Sprintf("b%d", i)
		if err := Add(context.Background(), AddOptions{Workdir: wd, Branch: branch, Base: tc.base}); err != nil {
			t.Fatalf("Add --base %s: %v", tc.base, err)
		}
		if got := stackbase.Pending(wd, branch); got != tc.want {
			t.Errorf("--base %s: pending stack base = %q, want %q", tc.base, got, tc.want)
		}
	}

	if err := stackbase.SetPending(wd, "stale", "release/1.x"); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, wd, "stale")
	if got := stackbase.Pending(wd, "stale"); got != "" {
		t.Errorf("a new branch kept a stale stack base %q", got)
	}
}

// TestRemoveReportsRemoteBranchOnlyWhenItExists: removing the worktree of a
// landed branch that was never pushed must not claim a remote branch was
// kept (it used to print "kept remote branch origin/feature"); once the
// branch is on origin, the kept remote is still reported.
func TestRemoveReportsRemoteBranchOnlyWhenItExists(t *testing.T) {
	for _, pushed := range []bool{false, true} {
		t.Run(fmt.Sprintf("pushed=%v", pushed), func(t *testing.T) {
			wd := setupOriginClone(t)
			mustAdd(t, wd, "feature")
			if pushed {
				runGit(t, wd, "push", "-q", "origin", "feature")
			}
			var out bytes.Buffer
			if err := remove(context.Background(), RemoveOptions{Workdir: wd, Target: "feature", Out: &out}, cleanup.Run); err != nil {
				t.Fatalf("Remove: %v\n%s", err, out.String())
			}
			if localBranchExists(t, wd, "feature") {
				t.Fatal("feature branch still exists")
			}
			const kept = "kept remote branch origin/feature (server config unavailable)"
			if got := strings.Contains(out.String(), kept); got != pushed {
				t.Fatalf("output has %q = %v; want %v:\n%s", kept, got, pushed, out.String())
			}
			if !pushed && strings.Contains(out.String(), "remote branch") {
				t.Fatalf("origin has no feature branch; output must not mention one:\n%s", out.String())
			}
		})
	}
}
