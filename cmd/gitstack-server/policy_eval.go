package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/policyscript"
)

// policyEvalCommand is the hidden command a serving process runs a repo's
// .gitstack/policy.star in: the server starts its own binary as
// `gitstack-server policy-eval` for each evaluation that is not memoized
// (policyscript.Subprocess), and the child caps its own memory before it
// reads the script (policyscript.EvalMain). Starlark bounds a script's
// steps but not its memory, and a review's own policy.star runs for
// anyone who can push one, so no script runs in the server's memory.
func policyEvalCommand() *cli.Command {
	return &cli.Command{
		Name:   "policy-eval",
		Usage:  "internal: evaluate a policy.star in a capped child process",
		Hidden: true,
		Action: func(context.Context, *cli.Command) error {
			os.Exit(policyscript.EvalMain(os.Stdin, os.Stdout))
			return nil
		},
	}
}

// usePolicyEvaluator sends every policy.star compile and run of this
// process to a policy-eval child of its own binary.
func usePolicyEvaluator() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the server binary to evaluate policy.star in: %w", err)
	}
	policyscript.UseEvaluator(&policyscript.Subprocess{Path: exe, Args: []string{"policy-eval"}})
	return nil
}
