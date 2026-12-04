package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/objectid"
	"github.com/alethi-dev/gitstack/internal/gs/revertop"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func revertCommand() *cli.Command {
	return &cli.Command{
		Name:      "revert",
		Usage:     "Revert one or more landed reviews as a new forward-revert stack",
		ArgsUsage: "[<review-id>...]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "branch", Usage: "revert every landed review on this branch"},
			&cli.StringFlag{Name: "as", Usage: "name for the new revert branch (default: revert-<ids>)"},
			&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
			&cli.BoolFlag{Name: "continue", Usage: "resume a revert paused on a conflict"},
			&cli.BoolFlag{Name: "abort", Usage: "discard a paused revert and return to the original branch"},
		},
		Action: revertAction,
	}
}

func revertAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	if c.Bool("continue") && c.Bool("abort") {
		return fmt.Errorf("--continue and --abort are mutually exclusive")
	}
	renderOpts := renderOptions(c)

	// Recovery verbs run before any target resolution.
	if c.Bool("abort") {
		return revertop.Abort(ctx, wd, os.Stdout)
	}
	if c.Bool("continue") {
		cfg, err := loadServerConfig(ctx)
		if err != nil {
			return err
		}
		return revertop.Continue(ctx, cfg, wd, renderOpts, os.Stdout)
	}

	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	repo, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}

	branch := c.String("branch")
	ids := c.Args().Slice()
	switch {
	case branch != "" && len(ids) > 0:
		return fmt.Errorf("pass review ids or --branch, not both")
	case branch == "" && len(ids) == 0:
		return fmt.Errorf("usage: gs revert <review-id>... | --branch <name>")
	}

	client := reviewclient.New(cfg)
	var targets []revertop.Target
	if branch != "" {
		targets, err = landedTargetsForBranch(ctx, client, repo, branch)
	} else {
		targets, err = landedTargetsForIDs(ctx, client, repo, ids)
	}
	if err != nil {
		return err
	}

	newBranch := c.String("as")
	if newBranch == "" && branch != "" {
		newBranch = "revert-" + branch
	}
	return revertop.Start(ctx, revertop.Opts{
		Cfg:       cfg,
		RepoName:  repo,
		Workdir:   wd,
		Targets:   targets,
		NewBranch: newBranch,
		Render:    renderOpts,
		Stdout:    os.Stdout,
	})
}

// apiReviewLite is the slice of GET /reviews/{id} and the reviews-list entry
// that `gs revert` needs to build a target.
type apiReviewLite struct {
	ReviewID        string `json:"review_id"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	BranchName      string `json:"branch_name"`
	LandedMergeKind string `json:"landed_merge_kind"`
	LandedCommitSHA string `json:"landed_commit_sha"`
	// LandedBaseSHA is where a rebase land's commits start. Every review
	// shape the server sends carries the recorded one; for an older rebase
	// land that recorded none, only GET /reviews/{id} carries the one the
	// server derives.
	LandedBaseSHA string `json:"landed_base_sha"`
	LandedAt      string `json:"landed_at"`
}

// target is the review as a revert target. The landed commit ids go to git
// (merge-base, commit-tree, revert), so ids that are not object ids are
// refused here.
func (r apiReviewLite) target() (revertop.Target, error) {
	if err := objectid.OptionalFromServer("the landed commit of "+r.ReviewID, r.LandedCommitSHA); err != nil {
		return revertop.Target{}, err
	}
	if err := objectid.OptionalFromServer("the landed base of "+r.ReviewID, r.LandedBaseSHA); err != nil {
		return revertop.Target{}, err
	}
	return revertop.Target{
		ReviewID:      r.ReviewID,
		Title:         r.Title,
		Status:        r.Status,
		MergeKind:     r.LandedMergeKind,
		LandedSHA:     r.LandedCommitSHA,
		LandedBaseSHA: r.LandedBaseSHA,
		LandedAt:      r.LandedAt,
	}, nil
}

// landedTargetsForIDs fetches each named review. Ids are case-insensitive and
// de-duplicated; the engine validates that each is actually landed.
func landedTargetsForIDs(ctx context.Context, client *reviewclient.Client, repo string, ids []string) ([]revertop.Target, error) {
	var targets []revertop.Target
	seen := map[string]bool{}
	for _, raw := range ids {
		id := strings.ToUpper(strings.TrimSpace(raw))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		var r apiReviewLite
		if err := client.Do(ctx, "GET", "/repos/"+repo+"/reviews/"+id, nil, &r); err != nil {
			return nil, fmt.Errorf("look up %s: %w", id, err)
		}
		t, err := r.target()
		if err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, nil
}

// landedTargetsForBranch lists every landed review on a branch.
func landedTargetsForBranch(ctx context.Context, client *reviewclient.Client, repo, branch string) ([]revertop.Target, error) {
	q := url.Values{}
	q.Set("branch", branch)
	q.Set("status", "landed")
	var resp struct {
		Reviews []apiReviewLite `json:"reviews"`
	}
	if err := client.Do(ctx, "GET", "/repos/"+repo+"/reviews?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	if len(resp.Reviews) == 0 {
		return nil, fmt.Errorf("no landed reviews on branch %s", branch)
	}
	targets := make([]revertop.Target, 0, len(resp.Reviews))
	for _, r := range resp.Reviews {
		t, err := r.target()
		if err != nil {
			return nil, err
		}
		if t.IsRange() && t.LandedBaseSHA == "" {
			// A rebase land from before lands recorded their base: the
			// review itself carries the one the server derives.
			full, err := landedTargetsForIDs(ctx, client, repo, []string{r.ReviewID})
			if err != nil {
				return nil, err
			}
			t = full[0]
		}
		targets = append(targets, t)
	}
	return targets, nil
}
