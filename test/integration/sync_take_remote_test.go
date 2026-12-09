//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pickArgs returns the commits on the "gs pick ..." hint in out, nil when
// there is none.
func pickArgs(out string) []string {
	_, rest, ok := strings.Cut(out, "gs pick ")
	if !ok {
		return nil
	}
	rest, _, _ = strings.Cut(rest, ",")
	return strings.Fields(rest)
}

// When another clone changes the stack on the server while this clone holds
// a commit it never pushed, gs sync refuses and its hint is gs-only: take the
// server's stack, pick the named commit back on top, push. Following it word
// for word keeps both the other clone's change and this clone's commit.
func TestSyncTakeRemoteThenPickRecoversUnpushedCommit(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGS(t, clone, "switch", "-c", "feat")
	for _, f := range []string{"one", "two"} {
		writeFile(t, clone, f+".txt", f+"\n")
		mustGS(t, clone, "add", f+".txt")
		mustGS(t, clone, "commit", "-m", "add "+f, "--review", "-t", "add "+f)
	}

	// bob revises R1 from his own clone; the server restacks R2 onto it.
	parent := t.TempDir()
	mustGSAs(t, "bob", parent, "clone", repo, "bob")
	bob := filepath.Join(parent, "bob")
	mustGitIn(t, bob, "config", "user.email", "bob@gitstack.test")
	mustGitIn(t, bob, "config", "user.name", "bob")
	mustGSAs(t, "bob", bob, "checkout", "feat")
	mustGSAs(t, "bob", bob, "checkout", "R1")
	writeFile(t, bob, "one.txt", "one, revised by bob\n")
	mustGSAs(t, "bob", bob, "add", "one.txt")
	mustGSAs(t, "bob", bob, "amend", "--no-edit")
	mustGSAs(t, "bob", bob, "push")

	// alice commits on top without pushing, then syncs.
	writeFile(t, clone, "four.txt", "four\n")
	mustGS(t, clone, "add", "four.txt")
	mustGS(t, clone, "commit", "-m", "add four")
	mine := revParse(t, clone, "HEAD")

	out, err := runGS(clone, "sync")
	if err == nil {
		t.Fatalf("sync over a moved stack with an unpushed commit succeeded:\n%s", out)
	}
	if !strings.Contains(out, "next: gs sync --take-remote") {
		t.Fatalf("refusal does not offer gs sync --take-remote:\n%s", out)
	}
	if picks := pickArgs(out); len(picks) != 1 || !strings.HasPrefix(mine, picks[0]) {
		t.Fatalf("refusal names picks %v, want only the unpushed commit %s:\n%s", picks, mine[:7], out)
	}
	assertNoRawGitHint(t, out)

	out = mustGS(t, clone, "sync", "--take-remote")
	picks := pickArgs(out)
	if len(picks) != 1 || !strings.HasPrefix(mine, picks[0]) || !strings.Contains(out, "refs/gitstack/backup/feat/") {
		t.Fatalf("take-remote does not name the backup and the pick of %s:\n%s", mine[:7], out)
	}
	mustGS(t, clone, append([]string{"pick"}, picks...)...)
	mustGS(t, clone, "push")

	for f, want := range map[string]string{"one.txt": "one, revised by bob\n", "four.txt": "four\n"} {
		if b, _ := os.ReadFile(filepath.Join(clone, f)); string(b) != want {
			t.Errorf("after the recovery %s = %q, want %q", f, b, want)
		}
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "rev-list", "--count", "origin/main..origin/feat")); got != "3" {
		t.Errorf("origin/feat has %s commits above main, want bob's R1, R2 and the picked commit", got)
	}
}

// assertNoRawGitHint fails when gs output tells the user to run a raw git
// write.
func assertNoRawGitHint(t *testing.T, out string) {
	t.Helper()
	for _, verb := range []string{"git reset", "git branch", "git checkout", "git rebase", "git push", "git commit", "git cherry-pick"} {
		if strings.Contains(out, verb) {
			t.Errorf("output tells the user to run %q:\n%s", verb, out)
		}
	}
}

// A commit made on a local main that origin/main has moved past makes gs
// sync on main refuse. Its hint is gs-only and works as printed: move the
// commit onto a branch, sync, carve and land it, and gs cleanup brings main
// back to origin/main.
func TestSyncDivergedMainRecoversThroughABranch(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	writeFile(t, clone, "typo.txt", "fixed\n")
	mustGS(t, clone, "add", "typo.txt")
	mustGS(t, clone, "commit", "-m", "docs: fix the typo")
	landOnMainFromSecondClone(t, repo, "other.txt")

	out, err := runGS(clone, "sync")
	if err == nil || !strings.Contains(out, "diverged") {
		t.Fatalf("sync on a diverged main: err=%v\n%s", err, out)
	}
	for _, want := range []string{"next: gs switch -c <branch>", "gs review create", "gs cleanup"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal lacks %q:\n%s", want, out)
		}
	}
	assertNoRawGitHint(t, out)

	mustGS(t, clone, "switch", "-c", "fix-typo")
	mustGS(t, clone, "sync")
	mustGS(t, clone, "review", "create", "-t", "docs: fix the typo")
	mustGS(t, clone, "submit")
	mustGS(t, clone, "cleanup")

	if got := strings.TrimSpace(mustGitIn(t, clone, "symbolic-ref", "--short", "HEAD")); got != "main" {
		t.Fatalf("after cleanup HEAD is on %q, want main", got)
	}
	if local, remote := revParse(t, clone, "refs/heads/main"), revParse(t, clone, "refs/remotes/origin/main"); local != remote {
		t.Fatalf("main %s is not origin/main %s after cleanup", local, remote)
	}
	if b, _ := os.ReadFile(filepath.Join(clone, "typo.txt")); string(b) != "fixed\n" {
		t.Errorf("typo.txt = %q after the land", b)
	}
}
