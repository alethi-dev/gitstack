//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installHook writes an executable shell hook into dir.
func installHook(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// installLoggingHooks installs pre-commit, prepare-commit-msg, commit-msg and
// post-commit hooks that append "<hook> <args>" to a log outside the clone.
// It returns the log's path and a reader that returns the logged runs joined
// with "|" and empties the log.
func installLoggingHooks(t *testing.T, clone string) (string, func() string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "hooks.log")
	hooks := filepath.Join(clone, ".git", "hooks")
	for _, h := range []string{"pre-commit", "commit-msg", "post-commit"} {
		installHook(t, hooks, h, `echo "`+h+`" >> `+log)
	}
	installHook(t, hooks, "prepare-commit-msg", `shift; echo "prepare-commit-msg $*" >> `+log)
	return log, func() string {
		b, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return strings.ReplaceAll(strings.TrimSpace(string(b)), "\n", "|")
	}
}

// TestCommitHooksPreCommitFailureCommitsNothing: a failing pre-commit stops
// gs commit before anything is written. The branch, the manifest and the
// staged change stay as they were.
func TestCommitHooksPreCommitFailureCommitsNothing(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	installHook(t, filepath.Join(clone, ".git", "hooks"), "pre-commit", `echo "lint: trailing whitespace"; exit 1`)

	before := manifestJSON(loadManifest(t, clone))
	head := revParse(t, clone, "HEAD")
	writeFile(t, clone, "new.txt", "new \n")
	mustGitIn(t, clone, "add", "new.txt")

	out, err := runGS(clone, "commit", "-m", "add new")
	if err == nil {
		t.Fatalf("gs commit with a failing pre-commit succeeded:\n%s", out)
	}
	for _, want := range []string{"lint: trailing whitespace", "pre-commit hook failed (exit status 1)", "nothing was committed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if got := revParse(t, clone, "HEAD"); got != head {
		t.Errorf("HEAD moved %s -> %s", head, got)
	}
	if after := manifestJSON(loadManifest(t, clone)); after != before {
		t.Errorf("manifest changed:\nbefore %s\nafter  %s", before, after)
	}
	if staged := strings.TrimSpace(mustGitIn(t, clone, "diff", "--cached", "--name-only")); staged != "new.txt" {
		t.Errorf("staged = %q, want new.txt still staged", staged)
	}
}

// TestCommitHooksPreCommitStagedChangeIsCommitted: what pre-commit stages
// goes into the commit, as with git commit.
func TestCommitHooksPreCommitStagedChangeIsCommitted(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	installHook(t, filepath.Join(clone, ".git", "hooks"), "pre-commit",
		`echo generated > gen.txt && git add gen.txt`)

	writeFile(t, clone, "new.txt", "new\n")
	mustGitIn(t, clone, "add", "new.txt")
	mustGS(t, clone, "commit", "-m", "add new")

	files := mustGitIn(t, clone, "show", "--name-only", "--format=", "HEAD")
	if !strings.Contains(files, "gen.txt") || !strings.Contains(files, "new.txt") {
		t.Errorf("HEAD files = %q, want gen.txt and new.txt", files)
	}
	if status := strings.TrimSpace(mustGitIn(t, clone, "status", "--porcelain", "--", "gen.txt")); status != "" {
		t.Errorf("gen.txt left uncommitted: %q", status)
	}
}

// TestCommitHooksCommitMsgRewritesMessage: the commit takes the message
// commit-msg leaves in the file; gs commit --review runs each hook once.
func TestCommitHooksCommitMsgRewritesMessage(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	log, readLog := installLoggingHooks(t, clone)
	installHook(t, filepath.Join(clone, ".git", "hooks"), "commit-msg",
		`printf '\nChange-Id: I0123456789\n' >> "$1"; echo commit-msg >> `+log)

	writeFile(t, clone, "new.txt", "new\n")
	mustGitIn(t, clone, "add", "new.txt")
	mustGS(t, clone, "commit", "-m", "add new", "--review", "-t", "add new")

	msg := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%B"))
	if msg != "add new\n\nChange-Id: I0123456789" {
		t.Errorf("message = %q, want commit-msg's trailer", msg)
	}
	if got, want := readLog(), "pre-commit|prepare-commit-msg message|commit-msg|post-commit"; got != want {
		t.Errorf("hooks ran %q, want %q", got, want)
	}
}

// TestCommitHooksNoVerify: --no-verify (and -n) skip pre-commit and
// commit-msg on gs commit and gs amend, as with git commit.
func TestCommitHooksNoVerify(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	hooks := filepath.Join(clone, ".git", "hooks")
	installHook(t, hooks, "pre-commit", "exit 1")
	installHook(t, hooks, "commit-msg", "exit 1")

	writeFile(t, clone, "a.txt", "a\n")
	mustGitIn(t, clone, "add", "a.txt")
	if out, err := runGS(clone, "commit", "-m", "add a"); err == nil {
		t.Fatalf("hooks did not run:\n%s", out)
	}
	mustGS(t, clone, "commit", "--no-verify", "-m", "add a")

	writeFile(t, clone, "b.txt", "b\n")
	mustGitIn(t, clone, "add", "b.txt")
	mustGS(t, clone, "commit", "-n", "-m", "add b")

	writeFile(t, clone, "b.txt", "b2\n")
	mustGitIn(t, clone, "add", "b.txt")
	if out, err := runGS(clone, "amend", "--no-edit"); err == nil {
		t.Fatalf("hooks did not run on amend:\n%s", out)
	}
	mustGS(t, clone, "amend", "-n", "--no-edit")
	if msg := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%s")); msg != "add b" {
		t.Errorf("amended subject = %q, want add b", msg)
	}
}

// TestMidStackAmendRunsHooksOnlyForTheAmend: a mid-stack gs amend runs the
// hooks once, for the commit the user amends. The reviews above are replayed
// with hooks off, so hooks that would refuse those commits never see them.
func TestMidStackAmendRunsHooksOnlyForTheAmend(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	log, readLog := installLoggingHooks(t, clone)
	hooks := filepath.Join(clone, ".git", "hooks")
	// Refuse any message but the user's: a restack that ran this hook on R2
	// or R3 would stop. The rebase hooks would stop it too.
	installHook(t, hooks, "commit-msg", `grep -q "^R1 " "$1" || { echo "refused: $(head -1 "$1")"; exit 1; }; echo commit-msg >> `+log)
	installHook(t, hooks, "pre-rebase", "exit 1")
	installHook(t, hooks, "post-rewrite", "exit 1")

	r2Old, r3Old := reviewTip(t, clone, "R2"), reviewTip(t, clone, "R3")
	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "r1.txt", "r1 amended\n")
	mustGS(t, clone, "add", "r1.txt")
	mustGS(t, clone, "amend", "-m", "R1 amended")

	if got, want := readLog(), "pre-commit|prepare-commit-msg message|commit-msg|post-commit"; got != want {
		t.Errorf("amend ran hooks %q, want %q", got, want)
	}
	if reviewTip(t, clone, "R2") == r2Old || reviewTip(t, clone, "R3") == r3Old {
		t.Fatal("R2/R3 were not restacked")
	}
	if subj := strings.TrimSpace(mustGitIn(t, clone, "log", "--format=%s", "-3", "refs/heads/feat")); subj != "R3 commit\nR2 commit\nR1 amended" {
		t.Errorf("branch subjects = %q", subj)
	}

	// A mid-stack insert: the same, once for the new commit.
	writeFile(t, clone, "r1b.txt", "r1b\n")
	mustGS(t, clone, "add", "r1b.txt")
	mustGS(t, clone, "commit", "-m", "R1 follow-up")
	if got, want := readLog(), "pre-commit|prepare-commit-msg message|commit-msg|post-commit"; got != want {
		t.Errorf("mid-stack commit ran hooks %q, want %q", got, want)
	}
	if subj := strings.TrimSpace(mustGitIn(t, clone, "log", "--format=%s", "-4", "refs/heads/feat")); subj != "R3 commit\nR2 commit\nR1 follow-up\nR1 amended" {
		t.Errorf("branch subjects = %q", subj)
	}
	if out, err := runGS(clone, "push"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
}

// TestMidStackPreCommitUnstagedRewriteRefuses: mid-stack, a pre-commit hook
// that rewrites a tracked file without staging it would have its edit thrown
// away by the restack, so gs refuses and commits nothing until it is staged.
func TestMidStackPreCommitUnstagedRewriteRefuses(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	mustGS(t, clone, "checkout", "R1")
	installHook(t, filepath.Join(clone, ".git", "hooks"), "pre-commit", `printf 'formatted\n' > r1.txt`)

	r1Old := reviewTip(t, clone, "R1")
	writeFile(t, clone, "r1.txt", "r1 amended\n")
	mustGS(t, clone, "add", "r1.txt")
	out, err := runGS(clone, "amend", "-m", "R1 amended")
	if err == nil {
		t.Fatalf("expected amend to refuse unstaged hook edits; got success\n%s", out)
	}
	if !strings.Contains(out, "unstaged changes") {
		t.Errorf("amend output = %q, want it to name the unstaged changes", out)
	}
	if got := reviewTip(t, clone, "R1"); got != r1Old {
		t.Errorf("R1 tip moved to %s after a refused amend", got)
	}
	if got := readFile(t, clone, "r1.txt"); got != "formatted\n" {
		t.Errorf("r1.txt = %q, want the hook's rewrite kept", got)
	}

	mustGS(t, clone, "add", "r1.txt")
	mustGS(t, clone, "amend", "-m", "R1 amended")
}

// TestCommitHooksRespectHooksPath: hooks come from core.hooksPath when it is
// set, as git commit finds them.
func TestCommitHooksRespectHooksPath(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	mustGitIn(t, clone, "config", "core.hooksPath", ".githooks")
	installHook(t, filepath.Join(clone, ".githooks"), "pre-commit", `echo "from hooksPath"; exit 1`)
	// The default folder is no longer where git looks.
	installHook(t, filepath.Join(clone, ".git", "hooks"), "commit-msg", "exit 1")

	writeFile(t, clone, "a.txt", "a\n")
	mustGitIn(t, clone, "add", "a.txt")
	out, err := runGS(clone, "commit", "-m", "add a")
	if err == nil || !strings.Contains(out, "from hooksPath") {
		t.Fatalf("core.hooksPath pre-commit did not run (err %v):\n%s", err, out)
	}

	installHook(t, filepath.Join(clone, ".githooks"), "pre-commit", "exit 0")
	mustGS(t, clone, "commit", "-m", "add a")
}
