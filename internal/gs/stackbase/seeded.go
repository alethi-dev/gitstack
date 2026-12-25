package stackbase

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
)

// CheckSeeded explains why the stack on the checked-out branch has no base
// when the cause is a repo whose default branch is empty, and points at
// `gs repo seed`. It returns nil when the base is fine or the cause is
// something else, so callers keep their own error. It covers two states:
//
//   - the default branch has no commits on the server, and
//   - the default branch holds only its empty seed commit, and the branch
//     (or its lack of commits) does not build on it.
//
// Only a stack based on the default branch qualifies: `gs repo seed` seeds
// nothing else. The first state costs one ls-remote, and only when the
// remote-tracking ref is missing locally.
func CheckSeeded(ctx context.Context, wd, remote string) error {
	if remote == "" {
		remote = "origin"
	}
	branch, _ := gitexec.Output(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD")
	base := Resolve(ctx, wd, remote, branch)
	if base != trunk.DefaultBranch(ctx, wd, remote) {
		return nil
	}
	tracking := "refs/remotes/" + remote + "/" + base
	if !gitexec.RefExists(ctx, wd, tracking) {
		if !remoteMissing(ctx, wd, remote, base) {
			return nil
		}
		return repostate.RecoveryErr(
			fmt.Sprintf("%s has no commits yet, so there is nothing to stack reviews on", base),
			fmt.Sprintf("gs repo seed   (gives %s an empty first commit; your commits move on top of it)", base),
		)
	}
	if tree, err := gitexec.Output(ctx, wd, "ls-tree", tracking); err != nil || tree != "" {
		return nil
	}
	name := branch
	if name == "" {
		name = "HEAD"
	}
	head, err := gitexec.Output(ctx, wd, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil || head == "" {
		return repostate.RecoveryErr(
			fmt.Sprintf("%s has no commits yet", name),
			fmt.Sprintf("gs repo seed   (starts %s from %s's first commit)", name, base),
		)
	}
	if _, err := gitexec.Output(ctx, wd, "merge-base", head, tracking); err == nil {
		return nil
	}
	return repostate.RecoveryErr(
		fmt.Sprintf("%s does not start from %s's first commit", name, base),
		fmt.Sprintf("gs repo seed   (moves %s onto %s)", name, base),
	)
}

// remoteMissing reports whether remote positively lacks refs/heads/<base>.
// An unreachable remote is not proof, so it reports false.
func remoteMissing(ctx context.Context, wd, remote, base string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", wd, "ls-remote", "--exit-code", remote, "refs/heads/"+base)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	err := cmd.Run()
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 2
}
