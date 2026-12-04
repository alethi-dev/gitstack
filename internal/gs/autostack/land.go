package autostack

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
)

// landInPlace rewrites the current branch to the (validated, auto-fixed) stack
// tip, after recording a backup ref at the current tip. The reset moves the
// working tree from HEAD to the final stack: in a no-fix run that tree is
// identical to HEAD (pure reorganization), and when auto-fixes applied
// it differs from HEAD by exactly the recorded gate-delta — both cases are
// intended and fully recoverable from the backup ref. Must be called while HEAD
// is on `branch`, before the stack's worktree is cleaned up.
func landInPlace(ctx context.Context, wd, branch string, stack *decompose.Stack) error {
	cur, err := git(ctx, wd, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if _, err := git(ctx, wd, "update-ref", "refs/autostack/backup/"+branch, cur); err != nil {
		return err
	}
	tip := stack.Commits[len(stack.Commits)-1]
	// Moves branch+HEAD+index to the final stack tip (working tree changes only
	// by the gate-delta, if any auto-fixes applied).
	if _, err := git(ctx, wd, "reset", "--hard", tip); err != nil {
		return err
	}
	return nil
}
