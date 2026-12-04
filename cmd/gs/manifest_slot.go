package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// branchReviewsLister asks the server for a branch's reviews in the repo
// behind wd's origin. Config and repo resolve lazily, so callers that never
// reach the server question pay nothing.
func branchReviewsLister(wd string) repostate.BranchReviewsFunc {
	return func(ctx context.Context, branch string) ([]reviewclient.ReviewSummary, error) {
		cfg, err := loadServerConfig(ctx)
		if err != nil {
			return nil, err
		}
		repo := repoutil.InferRepoFromOrigin(wd)
		if repo == "" {
			return nil, errors.New("could not infer repo from origin")
		}
		return reviewclient.BranchReviews(ctx, reviewclient.New(cfg), repo, branch)
	}
}

// claimManifestSlot frees the single per-worktree manifest slot when it holds
// another branch's stack that is safe to drop (repostate.ManifestDisposable),
// so a write verb on this branch doesn't trip over a landed stack's leftovers.
// A stack the server has never seen stays put and the verb is refused with the
// way to publish it. Detached HEAD with no last-branch, or no manifest at all,
// is left to the verb.
func claimManifestSlot(ctx context.Context, wd string) error {
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil || branch == "" {
		return nil
	}
	foreign, err := manifest.Load(wd)
	if err != nil || foreign.Branch == "" || foreign.Branch == branch {
		return nil
	}
	if !repostate.ManifestDisposable(ctx, wd, foreign, branchReviewsLister(wd)) {
		return foreignManifestErr(foreign.Branch, branch)
	}
	if err := manifest.Clear(wd); err != nil {
		return err
	}
	if len(foreign.Reviews) > 0 {
		fmt.Fprintf(os.Stderr, "gs: cleared leftover manifest for branch %s (nothing in it is unpublished)\n", foreign.Branch)
	}
	return nil
}

// foreignManifestErr is the refusal for a write verb whose manifest slot
// holds an unpublished stack for another branch: the file is the only copy of
// that stack mapping (issue #122), so the way out is publishing it.
func foreignManifestErr(foreign, current string) error {
	return repostate.RecoveryErr(
		fmt.Sprintf("the manifest slot holds an unpushed stack for %s; a write on %s would overwrite it", foreign, current),
		fmt.Sprintf("gs switch %s && gs push   (publish the stack, then gs switch %s and retry)", foreign, current),
	)
}
