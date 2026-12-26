package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/tokencmd"
)

// tokenCommand makes, lists and revokes scoped tokens: credentials for an
// unattended job (a CI run) that reach one repo, may push only the
// branches their patterns match, and expire.
func tokenCommand() *cli.Command {
	return &cli.Command{
		Name:  "token",
		Usage: "Make, list and revoke scoped tokens for CI and other unattended jobs",
		Description: "A scoped token reaches one repo. It may read it and, with --push, push the branches its patterns match\n" +
			"and open reviews on them; it never lands, approves or changes settings. It acts as you, as an agent, and expires.\n" +
			"A job uses it through GS_TOKEN and GS_SERVER.",
		Commands: []*cli.Command{
			{
				Name:  "create",
				Usage: "Make a scoped token and print it, the only time it is shown",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "the repository, <ns>/<name> (default: infer from origin)"},
					&cli.StringSliceFlag{Name: "push", Usage: "branch pattern the token may push (sync-upstream, sync-*; repeatable); none makes a token that may only read"},
					&cli.StringFlag{Name: "expires", Usage: "how long it lives: days (90d) or a duration (36h), 1h to 365d", Value: "90d"},
					&cli.StringFlag{Name: "name", Usage: "what the token is for, shown in lists and the audit log", Required: true},
				},
				Action: tokenCreateAction,
			},
			{
				Name:   "list",
				Usage:  "List your scoped tokens: repo, branches, expiry, last use",
				Action: tokenListAction,
			},
			{
				Name:      "revoke",
				Usage:     "Revoke a scoped token; it stops working at once",
				ArgsUsage: "<id>",
				Action:    tokenRevokeAction,
			},
		},
	}
}

func tokenCreateAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 0 {
		return fmt.Errorf("gs token create takes no arguments; name the repo with --repo <ns>/<name>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, c.String("repo"))
	if err != nil {
		return err
	}
	return tokencmd.Create(ctx, reviewclient.New(cfg), newRenderer(c, os.Stdout), tokencmd.CreateOptions{
		Repo: ns + "/" + name, Push: c.StringSlice("push"), Expires: c.String("expires"), Name: c.String("name"),
	})
}

func tokenListAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	return tokencmd.List(ctx, reviewclient.New(cfg), newRenderer(c, os.Stdout), time.Now())
}

func tokenRevokeAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return fmt.Errorf("usage: gs token revoke <id> (gs token list shows the ids)")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	return tokencmd.Revoke(ctx, reviewclient.New(cfg), os.Stdout, c.Args().First(), renderOptions(c).JSON)
}
