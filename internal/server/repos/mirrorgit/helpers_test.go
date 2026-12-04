package mirrorgit

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func commitEmpty(t *testing.T, bare, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(gitCapture(t, bare, "mktree"))
	return strings.TrimSpace(gitCapture(t, bare, "commit-tree", tree, "-m", msg))
}

// testGitIdentity keeps commit-creating git calls hermetic: CI runners have no
// global git identity, and auto-detection fails on their hostnames.
var testGitIdentity = []string{
	"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
	"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
}

func gitCapture(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"--git-dir", bare}, args...)
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = append(cmd.Environ(), testGitIdentity...)
	if strings.Join(args, " ") == "mktree" {
		cmd.Stdin = strings.NewReader("")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", cmdArgs, err, out)
	}
	return string(out)
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(cmd.Environ(), testGitIdentity...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A pull never brings a CI branch from GitHub into the forge as a user
// branch.
func TestPullSkipsCIBranches(t *testing.T) {
	gs, gh, base := pullRepos(t)
	ciTip := commitOnParent(t, gh, base, "ci run")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/gitstack/ci/R7", ciTip)
	feat := commitOnParent(t, gh, base, "feature")
	mustGit(t, "", "--git-dir", gh, "update-ref", "refs/heads/feature", feat)

	rep, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actionFor(rep, "gitstack/ci/R7"); a.Action != "<absent>" {
		t.Errorf("CI branch action = %q; want it skipped", a.Action)
	}
	if out := gitCapture(t, gs, "for-each-ref", "refs/heads/gitstack/"); strings.TrimSpace(out) != "" {
		t.Errorf("CI branch pulled into the forge: %s", out)
	}
	if a := actionFor(rep, "feature"); a.Action != PullCreated {
		t.Errorf("feature action = %q; want %q", a.Action, PullCreated)
	}
}
