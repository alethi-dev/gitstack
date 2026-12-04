package main

import (
	"context"
	"os"

	"github.com/alethi-dev/gitstack/internal/gs/autostack"
	cli "github.com/urfave/cli/v3"
)

func autostackCommand() *cli.Command {
	return &cli.Command{
		Name:  "autostack",
		Usage: "Decompose the current branch into a clean stack of reviews",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
			&cli.BoolFlag{Name: "reset", Usage: "abandon existing reviews and re-autostack a pushed branch"},
		},
		Action: autostackAction,
	}
}

func autostackAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	return autostack.Run(ctx, cfg, autostack.Options{
		RepoName: repoName,
		Workdir:  wd,
		Remote:   "origin",
		Reset:    c.Bool("reset"),
		Stdout:   os.Stdout,
	})
}
