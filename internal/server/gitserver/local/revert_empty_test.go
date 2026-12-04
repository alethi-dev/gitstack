package local

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestRevertCommitsEmptyRevert pins how an empty revert is told apart: git
// revert of a change main already took back fails and says
// gitNothingToCommit, which revertCommits reports as an emptyRevertErr.
// The same failure from a cancelled run (a timeout kill) is never read as
// empty, since a killed git leaves a clean worktree too.
func TestRevertCommitsEmptyRevert(t *testing.T) {
	// The server's own locale never reaches git's message.
	t.Setenv("LANG", "de_DE.UTF-8")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LC_MESSAGES", "de_DE.UTF-8")
	bare := filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	cs := gittest.WriteCommits(t, bare,
		gittest.Commit{Files: map[string]string{"x.txt": "a\n"}, Message: "c0"},
		gittest.Commit{Parent: gittest.Mark(1), Files: map[string]string{"x.txt": "b\n"}, Message: "c1"},
		gittest.Commit{Parent: gittest.Mark(2), Files: map[string]string{"x.txt": "a\n"}, Message: "undo c1"},
	)
	undone, landed := cs[2], cs[1]
	targets := []revertplan.Target{{ReviewID: "R1", LandedSHA: landed, MergeKind: store.MergeKindSquash}}

	// git's own words, which the check matches.
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := gitcmd.Command(context.Background(), gitcmd.Options{GitDir: bare}, "worktree", "add", "--detach", wt, undone).CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	env := []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_EDITOR=true"}
	out, err := gitcmd.Command(context.Background(), gitcmd.Options{Dir: wt, Env: env}, "revert", "--no-edit", landed).CombinedOutput()
	if err == nil || !strings.Contains(string(out), gitNothingToCommit) {
		t.Fatalf("git revert of an undone change: err %v, output %q; want a failure saying %q", err, out, gitNothingToCommit)
	}

	_, conflict, err := revertCommits(context.Background(), bare, undone, targets, gitcmd.CommitOptions{})
	var empty *emptyRevertErr
	if !errors.As(err, &empty) || empty.reviewID != "R1" || conflict != "" {
		t.Fatalf("revertCommits = conflict %q, err %v; want an emptyRevertErr for R1", conflict, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := revertCommits(ctx, bare, undone, targets, gitcmd.CommitOptions{}); err == nil || errors.As(err, &empty) {
		t.Fatalf("a cancelled revert = %v; want a plain error, never nothing_to_revert", err)
	}
}
