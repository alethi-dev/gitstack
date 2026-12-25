package remoteinfo

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
)

func TestRunShowsRemoteBranchAndUpstream(t *testing.T) {
	wd := setupRemoteWorktree(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	gittest.WriteFile(t, wd, "feature.txt", "feature\n")
	gittest.Git(t, wd, "add", "feature.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "feature change")
	gittest.Git(t, wd, "push", "-q", "-u", "origin", "feature")

	var out bytes.Buffer
	if err := Run(context.Background(), Options{Workdir: wd, Out: &out}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"remote:       origin",
		"repo:         alice/site",
		"branch:       feature",
		"upstream:     origin/feature",
		"remote branch: origin/feature",
		"(matches local HEAD)",
		"remote HEAD:  origin/main",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("remote output missing %q:\n%s", want, got)
		}
	}
}

func TestRunShowsMissingRemoteBranch(t *testing.T) {
	wd := setupRemoteWorktree(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "local-only")

	var out bytes.Buffer
	if err := Run(context.Background(), Options{Workdir: wd, Out: &out}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "remote branch: missing on origin") {
		t.Fatalf("remote output missing branch warning:\n%s", got)
	}
	if !strings.Contains(got, "next: gs push") {
		t.Fatalf("remote output missing push hint:\n%s", got)
	}
}

func setupRemoteWorktree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "repos", "alice", "site.git")
	wd := filepath.Join(root, "work")
	gittest.Git(t, "", "init", "--bare", "-q", "-b", "main", bare)
	gittest.Git(t, "", "init", "-q", "-b", "main", wd)
	gittest.Git(t, wd, "config", "user.email", "alice@gitstack.test")
	gittest.Git(t, wd, "config", "user.name", "alice")
	gittest.WriteFile(t, wd, "README.md", "hello\n")
	gittest.Git(t, wd, "add", "README.md")
	gittest.Git(t, wd, "commit", "-q", "-m", "initial")
	gittest.Git(t, wd, "remote", "add", "origin", bare)
	gittest.Git(t, wd, "push", "-q", "-u", "origin", "main")
	return wd
}
