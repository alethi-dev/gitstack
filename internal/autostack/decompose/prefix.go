package decompose

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/alethi-dev/gitstack/internal/autostack/agent"
)

// PrefixResult is the build outcome at one commit (prefix) of the stack.
type PrefixResult struct {
	Index  int
	Commit string
	Title  string
	Built  bool
	Output string // build output captured on failure (truncated)
}

// CheckPrefixes checks out each commit of the stack in turn and runs buildCmd
// in the worktree, recording whether each prefix builds. It mutates the
// throwaway worktree (checkouts), which is fine because the worktree is
// discarded afterward.
func CheckPrefixes(ctx context.Context, stack *Stack, cut Cut, buildCmd []string) ([]PrefixResult, error) {
	if len(buildCmd) == 0 {
		return nil, fmt.Errorf("buildCmd must not be empty")
	}
	results := make([]PrefixResult, 0, len(stack.Commits))
	for i, sha := range stack.Commits {
		if _, err := gitRun(ctx, stack.WorktreeDir, "checkout", "--quiet", "--detach", sha); err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, buildCmd[0], buildCmd[1:]...)
		cmd.Dir = stack.WorktreeDir
		out, err := cmd.CombinedOutput()
		res := PrefixResult{Index: i, Commit: sha, Title: cut.Units[i].Title, Built: err == nil}
		if err != nil {
			res.Output = agent.Truncate(string(out), 2000)
		}
		results = append(results, res)
	}
	return results, nil
}
