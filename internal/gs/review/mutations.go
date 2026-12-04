package review

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func runSplit(ctx context.Context, c *client, opts Options) error {
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	atSHA, err := revParse(ctx, wd, opts.At)
	if err != nil {
		return err
	}
	body := map[string]any{
		"at_commit_sha": atSHA,
		"new_title":     opts.NewTitle,
	}
	var out struct {
		NewReviewID     string `json:"new_review_id"`
		PositionInStack int    `json:"position_in_stack"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/split", body, &out); err != nil {
		return err
	}
	m, err := manifest.Load(wd)
	if err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review split: server allocated %s but local manifest unreadable: %v", out.NewReviewID, err),
			"gs sync",
		)
	}
	if err := applySplitMutation(m, opts.ReviewID, out.NewReviewID, atSHA); err != nil {
		return fmt.Errorf("gs review split: %w", err)
	}
	if err := manifest.Save(wd, m); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review split: manifest write failed: %v", err),
			"gs sync",
		)
	}
	fmt.Fprintf(opts.Stdout, "split %s → %s (position %d)\n%s\n", opts.ReviewID, render.SafeLine(out.NewReviewID), out.PositionInStack,
		render.SafeLine(reviewclient.ReviewURL(c.cfg.Server, opts.RepoName, out.NewReviewID)))
	return nil
}

// runRetitle changes a review's title via the server review-update path. The
// title lives only on the server (not in the local manifest), so there is no
// manifest mutation to mirror.
func runRetitle(ctx context.Context, c *client, opts Options) error {
	body := map[string]any{"new_title": opts.NewTitle}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/retitle", body, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "retitled %s → %q\n", opts.ReviewID, opts.NewTitle)
	return nil
}

func runMerge(ctx context.Context, c *client, opts Options) error {
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	body := map[string]any{
		"lower_review_id": opts.ReviewID,
		"upper_review_id": opts.ReviewID2,
		"new_title":       opts.NewTitle,
	}
	var out struct {
		MergedReviewID string `json:"merged_review_id"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/merge_adjacent", body, &out); err != nil {
		return err
	}
	m, err := manifest.Load(wd)
	if err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review fold: server folded reviews but local manifest unreadable: %v", err),
			"gs sync",
		)
	}
	if err := applyMergeMutation(m, opts.ReviewID, opts.ReviewID2); err != nil {
		return fmt.Errorf("gs review fold: %w", err)
	}
	if err := manifest.Save(wd, m); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review fold: manifest write failed: %v", err),
			"gs sync",
		)
	}
	fmt.Fprintf(opts.Stdout, "folded into %s\n", render.SafeLine(out.MergedReviewID))
	return nil
}

func runReorder(ctx context.Context, c *client, opts Options) error {
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	branch := opts.Branch
	if branch == "" {
		b, err := currentBranch(ctx)
		if err != nil {
			return err
		}
		branch = b
	}
	body := map[string]any{
		"branch": lane.Key(ctx, branch),
		"order":  opts.ReviewIDs,
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/reorder", body, nil); err != nil {
		return err
	}
	m, err := manifest.Load(wd)
	if err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review reorder: server reordered but local manifest unreadable: %v", err),
			"gs sync",
		)
	}
	if err := applyReorderMutation(m, opts.ReviewIDs); err != nil {
		return fmt.Errorf("gs review reorder: %w", err)
	}
	if err := manifest.Save(wd, m); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review reorder: manifest write failed: %v", err),
			"gs sync",
		)
	}
	fmt.Fprintln(opts.Stdout, "reordered")
	return nil
}
