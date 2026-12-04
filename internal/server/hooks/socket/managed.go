package socket

import (
	"context"

	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// githubManagedBranch reports whether .gitstack/policy.toml on baseBranch
// marks branch as GitHub-managed. An invalid policy still marks the branches
// its github_managed list names; an unreadable one is an error.
func githubManagedBranch(ctx context.Context, bare, baseBranch, branch string) (bool, error) {
	if branch == "" || branch == baseBranch {
		return false, nil
	}
	return reviewpolicy.ManagedChecker(ctx, bare, baseBranch)(branch)
}
