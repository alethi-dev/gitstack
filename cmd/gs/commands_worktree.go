package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/worktree"
)

func worktreeCommand() *cli.Command {
	return &cli.Command{
		Name:  "worktree",
		Usage: "Manage linked worktrees with gs-aware branch handling",
		Commands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "Create a branch from remote trunk and a linked worktree for it",
				ArgsUsage: "<branch>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "path", Usage: "worktree location (default: <repo>/.worktrees/<branch>, auto-ignored via info/exclude)"},
					&cli.StringFlag{Name: "base", Usage: "start a new branch at this ref instead of remote trunk; a branch other than trunk (e.g. origin/release/1.x) also becomes the branch the stack lands into"},
				},
				Action: worktreeAddAction,
			},
			{
				Name:      "remove",
				Usage:     "Remove a worktree and, when its reviews are all landed/abandoned, the branch too",
				ArgsUsage: "<branch|path>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "force", Usage: "remove despite uncommitted changes or unlanded commits (the branch is kept)"},
					&cli.BoolFlag{Name: "keep-remote", Usage: "keep the remote branch even when it is safe to delete"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: worktreeRemoveAction,
			},
			{
				Name:   "list",
				Usage:  "List worktrees (passthrough to git worktree list)",
				Action: worktreeListAction,
			},
		},
	}
}

func worktreeAddAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return fmt.Errorf("usage: gs worktree add <branch> [--path <dir>] [--base <ref>]")
	}
	wd, _ := os.Getwd()
	return worktree.Add(ctx, worktree.AddOptions{
		Workdir: wd,
		Branch:  c.Args().First(),
		Path:    c.String("path"),
		Base:    c.String("base"),
		Out:     os.Stdout,
	})
}

func worktreeRemoveAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return fmt.Errorf("usage: gs worktree remove <branch|path>")
	}
	wd, _ := os.Getwd()
	// Config and repo are best-effort: without them the branch cleanup still
	// runs locally and just keeps the remote branch (cleanup's own rule).
	cfg, _ := loadConfig(ctx)
	if err := requireServerFor(ctx, cfg); err != nil {
		return err
	}
	repoName := c.String("repo")
	if repoName == "" {
		repoName = repoutil.InferRepoFromOrigin(wd)
	}
	return worktree.Remove(ctx, worktree.RemoveOptions{
		Workdir:    wd,
		Target:     c.Args().First(),
		Force:      c.Bool("force"),
		KeepRemote: c.Bool("keep-remote"),
		Repo:       repoName,
		Config:     cfg,
		Out:        os.Stdout,
	})
}

func worktreeListAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	return worktree.List(ctx, wd, os.Stdout)
}
