package autostack

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
)

// git runs `git -C dir args...` and returns the trimmed combined output. It is
// the package's git transport, shared by the intent/land/guard helpers. Hooks
// are off: autostack's commits are gs's, not ones the user authors.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return runGit(ctx, dir, commithooks.OffArgs(), args...)
}

// gitWithHooks runs git with the repo's hooks on: the branch push is the
// user's push, as gs push is, so their pre-push hook runs.
func gitWithHooks(ctx context.Context, dir string, args ...string) (string, error) {
	return runGit(ctx, dir, nil, args...)
}

// runGit runs `git -C dir pre... args...` and returns the trimmed combined
// output.
func runGit(ctx context.Context, dir string, pre []string, args ...string) (string, error) {
	full := append(append([]string{"-C", dir}, pre...), args...)
	out, err := exec.CommandContext(ctx, "git", full...).CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}
