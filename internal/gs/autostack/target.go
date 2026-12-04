package autostack

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// target is an evolving "target tree" T: a detached scratch worktree where
// auto-fix patches and formatter output are applied and committed. Each commit
// advances T. The stack is re-materialized from t.cur each round.
type target struct {
	repoDir string // the main repo (shares the object store)
	wt      string // scratch worktree dir
	cur     string // current T commit SHA
}

// newTarget creates a scratch worktree detached at start (= head on round 0).
func newTarget(ctx context.Context, repoDir, start string) (*target, func(), error) {
	wt, err := os.MkdirTemp("", "autostack-target-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		_, _ = git(ctx, repoDir, "worktree", "remove", "--force", wt)
		_ = os.RemoveAll(wt)
	}
	if _, err := git(ctx, repoDir, "worktree", "add", "--detach", wt, start); err != nil {
		cleanup()
		return nil, nil, err
	}
	return &target{repoDir: repoDir, wt: wt, cur: start}, cleanup, nil
}

// applyPatch applies a unified diff to the worktree via `git apply` (stdin).
// Returns an error if the patch does not apply cleanly (callers downgrade to flag).
func (t *target) applyPatch(ctx context.Context, patch string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", t.wt, "apply", "--whitespace=nowarn", "-")
	cmd.Stdin = strings.NewReader(patch)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git apply: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// runFormat runs the formatter command inside the worktree.
func (t *target) runFormat(ctx context.Context, formatCmd []string) error {
	if len(formatCmd) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, formatCmd[0], formatCmd[1:]...)
	cmd.Dir = t.wt
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("format %v: %w: %s", formatCmd, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// dirty reports whether the worktree has uncommitted changes.
func (t *target) dirty(ctx context.Context) (bool, error) {
	out, err := git(ctx, t.wt, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// commit stages everything and commits, advancing T. Returns the new SHA.
func (t *target) commit(ctx context.Context, msg string) (string, error) {
	if _, err := git(ctx, t.wt, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := git(ctx, t.wt, "commit", "--quiet", "-m", msg); err != nil {
		return "", err
	}
	sha, err := git(ctx, t.wt, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	t.cur = sha
	return sha, nil
}
