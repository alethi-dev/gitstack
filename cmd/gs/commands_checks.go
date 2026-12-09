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
			"review. A branch name shows the branch's tip on the server, which a local\n" +
			"branch such as main can lag; gs says so when the two differ. --wait waits\n" +
			"until every requested check finishes and exits non-zero when one failed.",
		Flags:  checksShowFlags(),
		Action: checksShowAction,
		Commands: []*cli.Command{
			{
				Name:      "run",
				Usage:     "Run a review's checks (default: the top review of the current branch)",
				ArgsUsage: "[<review-id>]",
				Description: "Asks the repo's builders for the checks policy.star wants on the review's\n" +
					"stack that were not asked for yet, as Run checks on the review page does. The\n" +
					"review must be ready. Asking again asks for nothing new.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: checksRunAction,
			},
			{
				Name:      "rerun",
				Usage:     "Rerun a review's checks that failed or errored (default: the top review of the current branch)",
				ArgsUsage: "[<review-id>]",
				Description: "Sends the required checks that failed or errored on the review's tip to\n" +
					"their builders again, on the same commit, as Rerun on the review page does.\n" +
					"Use it for a flaky failure; a real one needs a fix and a push.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: checksRerunAction,
			},
		},
	}
}

func checksRerunAction(ctx context.Context, c *cli.Command) error {
	return checksReviewAction(ctx, c, "rerun", func(o *review.Options) { o.ChecksRerun = true })
}

func checksRunAction(ctx context.Context, c *cli.Command) error {
	return checksReviewAction(ctx, c, "run", func(o *review.Options) { o.ChecksRun = true })
}

// checksReviewAction runs gs checks <sub> [r<n>] on the named review, or
// the top review of the current branch, with set choosing what it does.
func checksReviewAction(ctx context.Context, c *cli.Command, sub string, set func(*review.Options)) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	usage := "gs checks " + sub + " [r<n>]"
	if c.NArg() > 1 {
		return errors.New("usage: " + usage)
	}
	var id string
	if c.NArg() > 0 {
		if id, err = reviewid.ParseID(c.Args().First()); err != nil {
			return err
		}
	} else if id, err = topReviewID(wd, usage); err != nil {
		return err
	}
	opts := review.Options{
		RepoName: repoName,
		Workdir:  wd,
		ReviewID: id,
		Render:   renderOptions(c),
	}
	set(&opts)
	return review.Run(ctx, cfg, opts)
}

// topReviewID is the top review of the current branch's stack; usage is
// the command's usage line for the errors.
func topReviewID(wd, usage string) (string, error) {
	m, err := manifest.Load(wd)
	if err != nil {
		if errors.Is(err, manifest.ErrNotFound) {
			return "", fmt.Errorf("usage: %s (no current branch stack; pass a review id)", usage)
		}
		return "", err
	}
	if len(m.Reviews) == 0 {
		return "", fmt.Errorf("usage: %s (current branch has no reviews)", usage)
	}
	return m.Reviews[len(m.Reviews)-1].ReviewID, nil
}
