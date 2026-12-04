package reposeed

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// setIdentity gives commits an author and committer without depending on
// the machine's git config.
func setIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "alice")
	t.Setenv("GIT_AUTHOR_EMAIL", "alice@gitstack.test")
	t.Setenv("GIT_COMMITTER_NAME", "alice")
	t.Setenv("GIT_COMMITTER_EMAIL", "alice@gitstack.test")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func emptyRemote(t *testing.T) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "r.git")
	git(t, "", "init", "-q", "--bare", "--initial-branch=main", remote)
	return remote
}

// cloneOf is a fresh clone of remote on an unborn main.
func cloneOf(t *testing.T, remote string) string {
	t.Helper()
	wd := filepath.Join(t.TempDir(), "clone")
	git(t, "", "init", "-q", "--initial-branch=main", wd)
	git(t, wd, "remote", "add", "origin", remote)
	return wd
}

func commitFile(t *testing.T, wd, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, wd, "add", name)
	git(t, wd, "commit", "-q", "-m", "add "+name)
}

func TestPushSeedsEmptyCommit(t *testing.T) {
	setIdentity(t)
	remote := emptyRemote(t)
	wd := cloneOf(t, remote)

	sha, err := Push(context.Background(), wd, "origin", "main")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if got := git(t, remote, "rev-parse", "refs/heads/main"); got != sha {
		t.Fatalf("remote main = %s, want %s", got, sha)
	}
	if got := git(t, wd, "rev-parse", "refs/remotes/origin/main"); got != sha {
		t.Fatalf("origin/main = %s, want %s", got, sha)
	}
	if got := git(t, wd, "ls-tree", sha); got != "" {
		t.Fatalf("seed tree = %q, want empty", got)
	}
	if got := git(t, wd, "log", "-1", "--format=%s", sha); got != Message {
		t.Fatalf("seed message = %q, want %q", got, Message)
	}
}

func TestPushFallsBackToGitStackIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'user.useConfigOnly=true'")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	remote := emptyRemote(t)
	wd := cloneOf(t, remote)

	sha, err := Push(context.Background(), wd, "origin", "main")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if got := git(t, wd, "log", "-1", "--format=%an <%ae>", sha); got != "gitstack <noreply@gitstack.local>" {
		t.Fatalf("seed author = %q, want the gitstack identity", got)
	}
}

func TestRunWithoutClone(t *testing.T) {
	setIdentity(t)
	remote := emptyRemote(t)
	var out bytes.Buffer
	if err := Run(context.Background(), Options{Base: "main", URL: remote, Out: &out}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := git(t, remote, "ls-tree", "refs/heads/main"); got != "" {
		t.Fatalf("seed tree = %q, want empty", got)
	}
	if !strings.Contains(out.String(), "seeded main") {
		t.Fatalf("output = %q", out.String())
	}

	err := Run(context.Background(), Options{Base: "main", URL: remote})
	if !errors.Is(err, ErrAlreadySeeded) {
		t.Fatalf("second Run err = %v, want ErrAlreadySeeded", err)
	}
}

func TestRunStartsUnbornBranch(t *testing.T) {
	setIdentity(t)
	remote := emptyRemote(t)
	wd := cloneOf(t, remote)
	git(t, wd, "switch", "-q", "--orphan", "feature")
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Run(context.Background(), Options{Base: "main", Workdir: wd}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, want := git(t, wd, "rev-parse", "HEAD"), git(t, remote, "rev-parse", "refs/heads/main"); got != want {
		t.Fatalf("feature = %s, want main %s", got, want)
	}
	if got := git(t, wd, "status", "--porcelain"); got != "?? a.txt" {
		t.Fatalf("status = %q, want a.txt untracked", got)
	}
}

func TestRunMovesCommittedBranchOntoSeed(t *testing.T) {
	setIdentity(t)
	remote := emptyRemote(t)
	wd := cloneOf(t, remote)
	git(t, wd, "switch", "-q", "--orphan", "feature")
	commitFile(t, wd, "a.txt", "a\n")
	commitFile(t, wd, "b.txt", "b\n")

	var out bytes.Buffer
	if err := Run(context.Background(), Options{Base: "main", Workdir: wd, Out: &out}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	seed := git(t, remote, "rev-parse", "refs/heads/main")
	if got := git(t, wd, "rev-parse", "HEAD~2"); got != seed {
		t.Fatalf("HEAD~2 = %s, want the seed %s", got, seed)
	}
	if got := git(t, wd, "ls-tree", "--name-only", "HEAD"); got != "a.txt\nb.txt" {
		t.Fatalf("tree = %q, want a.txt and b.txt", got)
	}
	if !strings.Contains(out.String(), "moved 2 commit(s) on feature onto main") {
		t.Fatalf("output = %q", out.String())
	}
	if !strings.Contains(out.String(), "next: gs review create") {
		t.Fatalf("output missing next step: %q", out.String())
	}
}

func TestRunRefusesDirtyBranchThenFinishesOnRerun(t *testing.T) {
	setIdentity(t)
	remote := emptyRemote(t)
	wd := cloneOf(t, remote)
	git(t, wd, "switch", "-q", "--orphan", "feature")
	commitFile(t, wd, "a.txt", "a\n")
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Run(context.Background(), Options{Base: "main", Workdir: wd})
	if err == nil || !strings.Contains(err.Error(), "next: commit or stash your changes, then gs repo seed") {
		t.Fatalf("Run err = %v, want the uncommitted-changes refusal", err)
	}
	if err := exec.Command("git", "-C", remote, "rev-parse", "--verify", "refs/heads/main").Run(); err != nil {
		t.Fatal("main was not seeded before the refusal")
	}

	git(t, wd, "commit", "-q", "-am", "edit")
	if err := Run(context.Background(), Options{Base: "main", Workdir: wd}); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if got, want := git(t, wd, "rev-parse", "HEAD~2"), git(t, remote, "rev-parse", "refs/heads/main"); got != want {
		t.Fatalf("HEAD~2 = %s, want the seed %s", got, want)
	}
}

func TestRunRefusesBranchWithCommits(t *testing.T) {
	setIdentity(t)
	remote := emptyRemote(t)
	seeder := cloneOf(t, remote)
	commitFile(t, seeder, "a.txt", "a\n")
	git(t, seeder, "push", "-q", "origin", "main")

	wd := cloneOf(t, remote)
	err := Run(context.Background(), Options{Base: "main", Workdir: wd})
	if !errors.Is(err, ErrAlreadySeeded) {
		t.Fatalf("Run err = %v, want ErrAlreadySeeded", err)
	}
	if err.Error() != "main already has commits; nothing to seed" {
		t.Fatalf("Run err = %q", err.Error())
	}
}
