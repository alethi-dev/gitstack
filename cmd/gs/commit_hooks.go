package main

import (
	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
)

// noVerifyFlag is git commit's --no-verify (-n) for gs commit and gs amend:
// skip the pre-commit and commit-msg hooks.
func noVerifyFlag() cli.Flag {
	return &cli.BoolFlag{Name: "no-verify", Aliases: []string{"n"}, Usage: "skip the repo's pre-commit and commit-msg hooks"}
}

// hookMode is the hooks a user-authored commit runs: all of git commit's
// commit hooks, or with --no-verify only prepare-commit-msg and post-commit,
// as git commit --no-verify runs them.
func hookMode(c *cli.Command) commithooks.Mode {
	if c.Bool("no-verify") {
		return commithooks.NoVerify
	}
	return commithooks.All
}
