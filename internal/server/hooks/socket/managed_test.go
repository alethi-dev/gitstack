package socket

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

func TestGitHubManagedBranch(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	ctx := context.Background()
	if got, err := githubManagedBranch(ctx, bare, "main", "production"); err != nil || got {
		t.Fatalf("unborn base = %v, %v; want not managed", got, err)
	}
	gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/main", Message: "policy",
		Files: map[string]string{reviewpolicy.PolicyPath: "[mirror]\ngithub_managed = [\"production\"]\n"}})
	for branch, want := range map[string]bool{"production": true, "feature": false, "main": false} {
		if got, err := githubManagedBranch(ctx, bare, "main", branch); err != nil || got != want {
			t.Errorf("githubManagedBranch(%q) = %v, %v; want %v", branch, got, err, want)
		}
	}
	if msg := rejectManagedBranchPush("production"); msg == "" {
		t.Fatal("no refusal message")
	}
}
