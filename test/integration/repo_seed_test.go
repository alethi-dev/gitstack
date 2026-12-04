//go:build integration

package integration_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepoSeedUnblocksBranchCommittedOnEmptyRepo is the dead end a repo
// made without --seed used to leave: commits on a branch over an empty
// main, which no review could be carved from. The errors now point at
// gs repo seed, which seeds main and moves the branch onto it.
func TestRepoSeedUnblocksBranchCommittedOnEmptyRepo(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("seedclone%d", n)
	repoQual := "alice/" + repoName
	if out, err := runGS("", "repo", "create", repoName); err != nil {
		t.Fatalf("gs repo create %s: %v\n%s", repoName, err, out)
	}
	dir := filepath.Join(t.TempDir(), "clone")
	mustGS(t, "", "clone", repoQual, dir)
	mustGitIn(t, dir, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, dir, "config", "user.name", "alice")

	if out := mustGS(t, dir, "status"); !strings.Contains(out, "no commits yet") {
		t.Fatalf("gs status on an empty clone:\n%s", out)
	}
	mustGS(t, dir, "switch", "-c", "feature")
	writeFile(t, dir, "a.txt", "a\n")
	mustGS(t, dir, "add", "a.txt")
	mustGS(t, dir, "commit", "-m", "add a")
	writeFile(t, dir, "b.txt", "b\n")
	mustGS(t, dir, "add", "b.txt")
	mustGS(t, dir, "commit", "-m", "add b")

	for _, args := range [][]string{
		{"review", "create", "-t", "first"},
		{"review", "create", "c1", "-t", "first"},
		{"stack", "--commits"},
	} {
		out, err := runGS(dir, args...)
		if err == nil {
			t.Fatalf("gs %s on an empty main succeeded:\n%s", strings.Join(args, " "), out)
		}
		if !strings.Contains(out, "main has no commits yet") || !strings.Contains(out, "next: gs repo seed") {
			t.Fatalf("gs %s: want the empty-main error pointing at gs repo seed:\n%s", strings.Join(args, " "), out)
		}
	}

	out := mustGS(t, dir, "repo", "seed")
	for _, want := range []string{"seeded main", "moved 2 commit(s) on feature onto main", "next: gs review create"} {
		if !strings.Contains(out, want) {
			t.Fatalf("gs repo seed output missing %q:\n%s", want, out)
		}
	}
	if out, err := runGS(dir, "repo", "seed"); err == nil || !strings.Contains(out, "main already has commits") {
		t.Fatalf("second gs repo seed: want a refusal, got err=%v\n%s", err, out)
	}

	reviewCreate(t, dir, "", "first")
	if out := mustGS(t, dir, "submit", "R1"); !strings.Contains(out, "submitted R1") {
		t.Fatalf("submit output missing submitted line:\n%s", out)
	}
	mustGitIn(t, dir, "fetch", "-q", "origin", "main")
	if got := mustGitIn(t, dir, "show", "origin/main:b.txt"); got != "b\n" {
		t.Fatalf("origin/main:b.txt = %q, want landed content", got)
	}
}

// TestRepoSeedByName seeds an empty repo from outside any clone.
func TestRepoSeedByName(t *testing.T) {
	t.Parallel()
	n := repoCounter.Add(1)
	repoName := fmt.Sprintf("seedname%d", n)
	repoQual := "alice/" + repoName
	if out, err := runGS("", "repo", "create", repoName); err != nil {
		t.Fatalf("gs repo create %s: %v\n%s", repoName, err, out)
	}
	if out := mustGS(t, t.TempDir(), "repo", "seed", repoQual); !strings.Contains(out, "seeded main") {
		t.Fatalf("gs repo seed %s:\n%s", repoQual, out)
	}
	if out, err := runGS(t.TempDir(), "repo", "seed", repoQual); err == nil || !strings.Contains(out, "main already has commits") {
		t.Fatalf("second gs repo seed: want a refusal, got err=%v\n%s", err, out)
	}

	dir := filepath.Join(t.TempDir(), "clone")
	mustGS(t, "", "clone", repoQual, dir)
	mustGitIn(t, dir, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, dir, "config", "user.name", "alice")
	mustGS(t, dir, "switch", "-c", "feature")
	writeFile(t, dir, "a.txt", "a\n")
	mustGS(t, dir, "add", "a.txt")
	mustGS(t, dir, "commit", "-m", "add a", "--review", "-t", "first")
	if out := mustGS(t, dir, "submit", "R1"); !strings.Contains(out, "submitted R1") {
		t.Fatalf("submit output missing submitted line:\n%s", out)
	}
}
