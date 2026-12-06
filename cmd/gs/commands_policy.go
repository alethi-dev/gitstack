package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/policycheck"
)

// policyCommand groups the commands about a repo's landing policy script,
// .gitstack/policy.star.
func policyCommand() *cli.Command {
	return &cli.Command{
		Name:  "policy",
		Usage: "Try the repo's landing policy script, .gitstack/policy.star",
		Commands: []*cli.Command{{
			Name:  "check",
			Usage: "Run the working tree's .gitstack/policy.star against each review of the current stack, or a push",
			Description: "Runs always(r) and review(r) from the working tree's .gitstack/policy.star (not the base\n" +
				"branch's, so an edit can be tried before it is pushed) against each review of the current branch,\n" +
				"bottom-up, and against the uncovered commits above the top review as one more. Prints what each\n" +
				"review needs, blocks and warns on, and what the script printed; lines always(r) returned are\n" +
				"marked (always). The change facts come from the local clone and titles from each review's first\n" +
				"commit; nothing is judged, since LGTMs and check results live on the server. Every r.checks entry\n" +
				"reads as state \"none\", so a review whose verdict reads one is marked provisional, with the\n" +
				"checks it waits on.\n\n" +
				"With --push <ref>, runs push(p) instead, for a local branch or tag against its remote counterpart\n" +
				"(base for the default branch, tag for a tag, branch otherwise), and prints the checks it would run.\n" +
				"Changes nothing and needs no server.\n\n" +
				"Exits 1 when the script fails to compile or fails on any review or the push.",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "agent", Usage: "evaluate as if the reviews were pushed with an agent token (r.agent and r.author.agent are true)"},
				&cli.StringFlag{Name: "push", Usage: "run push(p) for this local branch or tag against its remote counterpart, in place of the stack"},
			},
			Action: policyCheckAction,
		}},
	}
}

func policyCheckAction(ctx context.Context, c *cli.Command) error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	// The handle recorded at login, read from the local config only; no
	// login means an unknown author.
	handle := ""
	if cfg, err := loadConfig(ctx); err == nil {
		handle = cfg.Handle
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the gs binary to run policy.star in: %w", err)
	}
	policycheck.UseChildProcess(exe)
	err = policycheck.Run(ctx, newRenderer(c, os.Stdout), policycheck.Options{
		Workdir: wd,
		Agent:   c.Bool("agent"),
		Handle:  handle,
		Push:    c.String("push"),
	})
	if errors.Is(err, policycheck.ErrFailed) {
		return exitStatus(1)
	}
	return err
}
