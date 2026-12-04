package decompose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// Stack is a materialized cut: a throwaway git worktree containing one commit
// per unit (Commits[0] is the bottom unit, last is the tip).
type Stack struct {
	WorktreeDir string
	Commits     []string
}

// Materialize builds cut as a stack of commits in a detached throwaway
// worktree rooted at base, applying each unit's files from head in order.
// The returned cleanup removes the worktree; call it when done. The cut must
// already have passed Validate against changed.
func Materialize(ctx context.Context, repoDir, base, head string, changed []FileChange, cut Cut) (*Stack, func(), error) {
	status := make(map[string]Status, len(changed))
	for _, fc := range changed {
		status[fc.Path] = fc.Status
	}

	wt, err := os.MkdirTemp("", "autostack-spike-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		// Detach the worktree registration, then remove the directory.
		_, _ = gitRun(ctx, repoDir, "worktree", "remove", "--force", wt)
		_ = os.RemoveAll(wt)
	}
	if _, err := gitRun(ctx, repoDir, "worktree", "add", "--detach", wt, base); err != nil {
		cleanup()
		return nil, nil, err
	}

	stack := &Stack{WorktreeDir: wt}
	for _, u := range cut.Units {
		for _, f := range u.Files {
			switch status[f] {
			case Added, Modified:
				if _, err := gitRun(ctx, wt, "checkout", head, "--", ":(literal)"+f); err != nil {
					cleanup()
					return nil, nil, fmt.Errorf("stage %s: %w", f, err)
				}
			case Deleted:
				if _, err := gitRun(ctx, wt, "rm", "--quiet", "--", ":(literal)"+f); err != nil {
					cleanup()
					return nil, nil, fmt.Errorf("remove %s: %w", f, err)
				}
			default:
				cleanup()
				return nil, nil, fmt.Errorf("file %s has no recorded status", f)
			}
		}
		if _, err := gitRun(ctx, wt,
			"commit", "--quiet", "-m", u.Title); err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("commit unit %q: %w", u.Title, err)
		}
		sha, err := gitRun(ctx, wt, "rev-parse", "HEAD")
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		stack.Commits = append(stack.Commits, sha)
	}
	return stack, cleanup, nil
}

// VerifyUnion reports whether the tree at tip is identical to the tree at head
// — i.e. the union of all unit diffs equals the original base..head diff with
// no net change introduced.
func VerifyUnion(ctx context.Context, repoDir, tip, head string) (bool, error) {
	_, err := gitRun(ctx, repoDir, "diff", "--quiet", tip, head)
	if err == nil {
		return true, nil
	}
	// `git diff --quiet` exits 1 when the trees differ and >1 on failure.
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}
