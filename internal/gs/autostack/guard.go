package autostack

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// alreadyStacked reports whether the branch already has a gitstack manifest
// with at least one review (i.e. it has been stacked/pushed before).
func alreadyStacked(wd, branch string) bool {
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil || m == nil {
		return false
	}
	return len(m.Reviews) > 0
}

// resetBranch brings a previously-stacked branch back to an autostack-able
// state: abandon its existing reviews (so there are no live review branches to
// force-push) and restore the branch to the backup ref if one exists.
func resetBranch(ctx context.Context, rc ReviewClient, repo, wd, branch string) error {
	m, err := manifest.LoadForBranch(wd, branch)
	if err == nil && m != nil {
		for _, row := range m.Reviews {
			if err := rc.AbandonReview(ctx, repo, row.ReviewID, "autostack --reset"); err != nil {
				return fmt.Errorf("abandon %s: %w", row.ReviewID, err)
			}
		}
	}
	backup := "refs/autostack/backup/" + branch
	if _, err := git(ctx, wd, "rev-parse", "--verify", "--quiet", backup); err == nil {
		if _, err := git(ctx, wd, "reset", "--hard", backup); err != nil {
			return err
		}
	}
	// Clear the branch's stacked state so alreadyStacked returns false; the
	// manifest is what marks the branch as stacked.
	return manifest.Clear(wd)
}
