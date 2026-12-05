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
			Usage: "Run the working tree's .gitstack/policy.star against each review of the current stack",
			Description: "Runs review(r) from the working tree's .gitstack/policy.star (not the base branch's, so an\n" +
				"edit can be tried before it is pushed) against each review of the current branch, bottom-up,\n" +
				"and against the uncovered commits above the top review as one more. Prints what each review\n" +
				"needs, blocks and warns on, and what the script printed. The change facts come from the local\n" +
				"clone and titles from each review's first commit; nothing is judged, since LGTMs and checks\n" +
				"live on the server. Changes nothing and needs no server.\n\n" +
				"Exits 1 when the script fails to compile or fails on any review.",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "agent", Usage: "evaluate as if the reviews were pushed with an agent token (r.agent and r.author.agent are true)"},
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
	})
	if errors.Is(err, policycheck.ErrFailed) {
		return exitStatus(1)
	}
	return err
}
