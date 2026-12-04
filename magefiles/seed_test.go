//go:build mage

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
)

func TestSeedMainWritesBranch(t *testing.T) {
	ctx := context.Background()
	bare := filepath.Join(t.TempDir(), "repo.git")
	if err := cmd.Run(ctx, cmd.WithCMD("git", "init", "--bare", "--initial-branch=main", bare)); err != nil {
		t.Fatal(err)
	}
	if err := seedMain(ctx, bare, "sandbox"); err != nil {
		t.Fatalf("seedMain: %v", err)
	}
	out, err := cmd.Output(ctx, cmd.WithCMD("git", "--git-dir="+bare, "rev-parse", "--verify", "refs/heads/main"))
	if err != nil {
		t.Fatalf("main ref missing: %v", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Error("empty main sha")
	}
	// Access is repo_grants rows now, never a file in the tree.
	ls, err := cmd.Output(ctx, cmd.WithCMD("git", "--git-dir="+bare, "ls-tree", "-r", "--name-only", "main"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ls), ".gitstack/owners.toml") {
		t.Errorf("main tree has owners.toml:\n%s", ls)
	}
}
