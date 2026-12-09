package statuscmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
)

// detachedRepo returns a repo with one commit and HEAD detached on it, as
// a paused rebase leaves it, with git's rebase-merge folder in place.
func detachedRepo(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
		{"commit", "-q", "--allow-empty", "-m", "c0"},
		{"checkout", "-q", "--detach"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gd, err := gsstate.ResolveGitDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gd, "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	return wd
}

// A gs sync paused on a conflict leaves HEAD detached; gs status names the
// branch the sync is restacking and prints the recovery banner.
func TestCollectPausedSyncNamesBranchAndBanner(t *testing.T) {
	wd := detachedRepo(t)
	if err := gsstate.Write(wd, &gsstate.State{
		Kind:       gsstate.KindRebaseInProgress,
		Operation:  gsstate.OpSyncRestack,
		BranchName: "feature",
	}); err != nil {
		t.Fatal(err)
	}

	v, err := collect(context.Background(), wd)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if v.Branch != "feature" {
		t.Fatalf("Branch = %q, want feature", v.Branch)
	}
	if !strings.HasPrefix(v.Banner, "! sync in progress\n  next: gs sync --continue") {
		t.Fatalf("Banner = %q, want the paused sync's banner", v.Banner)
	}
}

// A paused operation whose state names no branch still gets its banner:
// gs status reports the detached commit instead of failing.
func TestCollectPausedOperationWithoutBranchStillShowsBanner(t *testing.T) {
	wd := detachedRepo(t)

	v, err := collect(context.Background(), wd)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if !strings.HasPrefix(v.Banner, "! rebase in progress") {
		t.Fatalf("Banner = %q, want the paused rebase's banner", v.Banner)
	}
	if v.Branch != "" || v.DetachedAt == "" {
		t.Fatalf("Branch = %q, DetachedAt = %q, want only the detached commit", v.Branch, v.DetachedAt)
	}
	if got := renderStatus(plain(), v); !strings.Contains(got, "\ndetached at "+v.DetachedAt+" · ") {
		t.Fatalf("render = %q, want a detached-at line under the banner", got)
	}
}
