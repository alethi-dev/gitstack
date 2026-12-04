package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
)

func bisectCommand() *cli.Command {
	return &cli.Command{
		Name:            "bisect",
		Usage:           "Find the commit that introduced a bug (passthrough to git bisect; gs bisect reset returns to where it started)",
		ArgsUsage:       "start | bad | good | skip | run <cmd> | log | reset ...",
		SkipFlagParsing: true,
		Action:          bisectAction,
	}
}

// bisectAction passes through to git bisect. A bisect checks out the
// commits it tests, so it refuses to start over uncommitted changes or
// while a gs operation is paused; once started, every gs write verb
// refuses until `gs bisect reset` (repostate's bisect_in_progress).
func bisectAction(ctx context.Context, c *cli.Command) error {
	if helpOnly(c) {
		return cli.ShowCommandHelp(ctx, c.Root(), c.Name)
	}
	args := c.Args().Slice()
	wd, _ := os.Getwd()
	if _, bisecting := gsstate.BisectStart(wd); !bisecting && startsBisect(args) {
		if err := bisectStartable(ctx, wd); err != nil {
			return err
		}
	}
	// advice.statusHints off: when a bisect checks out the start branch
	// again, git would add "(use "git push" to publish your local
	// commits)", raw-git advice gs never gives.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "advice.statusHints=false", "bisect"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// startsBisect reports whether git bisect args can begin a bisect: every
// subcommand but the ones that only read or end one.
func startsBisect(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "help", "-h", "--help", "log", "view", "visualize", "terms", "reset":
		return false
	}
	return true
}

func bisectStartable(ctx context.Context, wd string) error {
	rs, err := repostate.Detect(ctx, repostate.Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		return err
	}
	if rs.InFlight {
		return rs.MustBeClean()
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if len(bytes.TrimSpace(out)) > 0 {
		return repostate.CodedRecoveryErr("uncommitted_changes",
			"uncommitted changes: a bisect checks out other commits, so it starts from a clean tree",
			"gs add <files> && gs commit -m \"...\"   (or git stash them first)")
	}
	return nil
}
