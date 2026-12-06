package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/review"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/reviewid"
)

func checksCommand() *cli.Command {
	return &cli.Command{
		Name:      "checks",
		Usage:     "Show a commit's checks, or start the required checks on a review's tip",
		ArgsUsage: "[<rev>]",
		Description: "gs checks <rev> shows the checks on a commit (default: HEAD): each requested\n" +
			"check's state, builder, summary and link, the checks reported on it, and\n" +
			"\"policy broken\" when the base branch's push(p) failed on it. It needs no\n" +
			"review. --wait waits until every requested check finishes and exits\n" +
			"non-zero when one failed.",
		Flags:  checksShowFlags(),
		Action: checksShowAction,
		Commands: []*cli.Command{
			{
				Name:      "run",
				Usage:     "Start the repo's CI workflow on a review's tip (default: the top review of the current branch)",
				ArgsUsage: "[<review-id>]",
				Description: "Starts the workflow named by dispatch under [checks] in .gitstack/policy.toml\n" +
					"on the review's branch, so the required checks run on its latest tip. The\n" +
					"review must be the top of its stack; a lower review runs CI with gs review ci.\n" +
					"Asking again for the same tip within a few minutes starts nothing new.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: checksRunAction,
			},
		},
	}
}

func checksRunAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs checks run [r<n>]")
	}
	var id string
	if c.NArg() > 0 {
		if id, err = reviewid.ParseID(c.Args().First()); err != nil {
			return err
		}
	} else if id, err = topReviewID(wd); err != nil {
		return err
	}
	return review.Run(ctx, cfg, review.Options{
		RepoName:  repoName,
		Workdir:   wd,
		ChecksRun: true,
		ReviewID:  id,
		Render:    renderOptions(c),
	})
}

// topReviewID is the top review of the current branch's stack.
func topReviewID(wd string) (string, error) {
	m, err := manifest.Load(wd)
	if err != nil {
		if errors.Is(err, manifest.ErrNotFound) {
			return "", fmt.Errorf("usage: gs checks run [r<n>] (no current branch stack; pass a review id)")
		}
		return "", err
	}
	if len(m.Reviews) == 0 {
		return "", fmt.Errorf("usage: gs checks run [r<n>] (current branch has no reviews)")
	}
	return m.Reviews[len(m.Reviews)-1].ReviewID, nil
}
