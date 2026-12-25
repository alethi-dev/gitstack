package initrepo

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
)

func TestRunInitializesDirectoryAgainstExistingRemote(t *testing.T) {
	ctx := context.Background()
	remote := newBareRemoteWithMain(t)
	target := filepath.Join(t.TempDir(), "site")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "README.md"), []byte("# site\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Run(ctx, Options{
		Workdir:  target,
		CloneURL: remote,
		Out:      &out,
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if _, err := os.Stat(filepath.Join(target, ".git")); err != nil {
		t.Fatalf("missing .git: %v", err)
	}
	if got := gittest.Git(t, target, "remote", "get-url", "origin"); got != remote {
		t.Fatalf("origin = %q, want %q", got, remote)
	}
	if got := gittest.Git(t, target, "branch", "--show-current"); got != "main" {
		t.Fatalf("branch = %q, want main", got)
	}
	if got := gittest.Git(t, target, "rev-parse", "--verify", "refs/remotes/origin/main"); got == "" {
		t.Fatal("origin/main was not fetched")
	}
	if _, err := os.Stat(filepath.Join(target, "README.md")); err != nil {
		t.Fatalf("untracked file not preserved: %v", err)
	}
	if !strings.Contains(out.String(), "next: gs switch -c <branch>") {
		t.Fatalf("output missing next step:\n%s", out.String())
	}
}

func TestRunSeedsEmptyRemote(t *testing.T) {
	setCommitIdentity(t)
	ctx := context.Background()
	remote := newEmptyBareRemote(t)
	target := filepath.Join(t.TempDir(), "site")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "README.md"), []byte("# site\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Run(ctx, Options{
		Workdir:  target,
		CloneURL: remote,
		Out:      &out,
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := gittest.Git(t, target, "branch", "--show-current"); got != "main" {
		t.Fatalf("branch = %q, want main", got)
	}
	head := gittest.Git(t, target, "rev-parse", "HEAD")
	if got := gittest.Git(t, remote, "rev-parse", "refs/heads/main"); got != head {
		t.Fatalf("remote main = %s, want the seed commit %s", got, head)
	}
	if got := gittest.Git(t, target, "rev-parse", "refs/remotes/origin/main"); got != head {
		t.Fatalf("origin/main = %s, want the seed commit %s", got, head)
	}
	if got := gittest.Git(t, target, "ls-tree", "HEAD"); got != "" {
		t.Fatalf("seed commit tree = %q, want empty", got)
	}
	if got := gittest.Git(t, target, "status", "--porcelain"); got != "?? README.md" {
		t.Fatalf("status = %q, want README.md untracked", got)
	}
	if !strings.Contains(out.String(), "next: gs switch -c <branch>") {
		t.Fatalf("output missing next step:\n%s", out.String())
	}
}

func TestRunSeedsEmptyRemoteForOtherBranch(t *testing.T) {
	setCommitIdentity(t)
	remote := newEmptyBareRemote(t)
	target := filepath.Join(t.TempDir(), "site")

	if err := Run(context.Background(), Options{
		Workdir:  target,
		CloneURL: remote,
		Branch:   "feature/x",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := gittest.Git(t, target, "branch", "--show-current"); got != "feature/x" {
		t.Fatalf("branch = %q, want feature/x", got)
	}
	if got, want := gittest.Git(t, target, "rev-parse", "HEAD"), gittest.Git(t, remote, "rev-parse", "refs/heads/main"); got != want {
		t.Fatalf("HEAD = %s, want remote main %s", got, want)
	}
	if err := exec.Command("git", "-C", remote, "rev-parse", "--verify", "refs/heads/feature/x").Run(); err == nil {
		t.Fatal("feature/x was pushed; want only main seeded")
	}
}

func TestRunRefusesExistingGitRepository(t *testing.T) {
	target := t.TempDir()
	gittest.Git(t, target, "init", "-q", "--initial-branch=main")

	err := Run(context.Background(), Options{
		Workdir:  target,
		CloneURL: "https://gitstack.test/alice/site.git",
	})
	if err == nil || !strings.Contains(err.Error(), "already inside a git repository") {
		t.Fatalf("Run err = %v, want already-inside-git error", err)
	}
}

func TestValidateBranch(t *testing.T) {
	dir := t.TempDir()

	err := ValidateBranch(context.Background(), dir, "bad..name")
	if err == nil || !strings.Contains(err.Error(), `invalid branch "bad..name"`) {
		t.Fatalf("ValidateBranch err = %v, want invalid-branch error", err)
	}

	if err := ValidateBranch(context.Background(), dir, "feature/x"); err != nil {
		t.Fatalf("ValidateBranch(feature/x) err = %v, want nil", err)
	}
}

// setCommitIdentity gives the seed commit an author and committer without
// depending on the machine's git config.
func setCommitIdentity(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "alice")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "alice@gitstack.test")
	}
}

func newEmptyBareRemote(t *testing.T) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "site.git")
	gittest.Git(t, "", "init", "-q", "--bare", "--initial-branch=main", remote)
	return remote
}

func newBareRemoteWithMain(t *testing.T) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "site.git")
	gittest.Git(t, "", "init", "-q", "--bare", "--initial-branch=main", remote)

	seed := filepath.Join(t.TempDir(), "seed")
	gittest.Git(t, "", "init", "-q", "--initial-branch=main", seed)
	gittest.Git(t, seed, "config", "user.email", "alice@gitstack.test")
	gittest.Git(t, seed, "config", "user.name", "alice")
	gittest.Git(t, seed, "commit", "-q", "--allow-empty", "-m", "initial")
	gittest.Git(t, seed, "remote", "add", "origin", remote)
	gittest.Git(t, seed, "push", "-q", "origin", "main")
	return remote
}
