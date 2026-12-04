package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

// oidcSameSubjects is the confirmation the server requires for an issuer
// rewrite (httpapi.OIDCRewriteConfirm).
const oidcSameSubjects = "same provider, same subjects"

func oidcCommand() *cli.Command {
	return &cli.Command{
		Name:     "oidc",
		Usage:    "Manage OIDC sign-in identities",
		Commands: []*cli.Command{oidcRewriteIssuerCommand()},
	}
}

// oidcRewriteIssuerCommand moves every OIDC identity at an old issuer to the
// server's configured one (GITSTACK_OIDC_ISSUER), for a provider whose
// issuer string changed while its accounts did not. It is never the
// default fix: an identity at an old issuer stops counting, and its user
// signs in another way and links the new one. Moving identities to a
// provider that gives the same subject to someone else hands them the
// account, so the operator must say it is the same provider with the same
// subjects, and repeat the old issuer.
func oidcRewriteIssuerCommand() *cli.Command {
	return &cli.Command{
		Name:      "rewrite-issuer",
		Usage:     "Move OIDC identities from an old issuer to the configured one (destructive)",
		ArgsUsage: "<old issuer>",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "same-provider-same-subjects", Usage: "confirm the configured issuer is the same provider and gives every person the same subject"},
			&cli.BoolFlag{Name: "dry-run", Usage: "count what would move; change nothing"},
			&cli.StringFlag{Name: "yes", Usage: "confirm by repeating the old issuer (non-interactive)"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			from := strings.TrimSuffix(strings.TrimSpace(c.Args().First()), "/")
			if from == "" {
				return fmt.Errorf("usage: gsadmin oidc rewrite-issuer <old issuer> --same-provider-same-subjects")
			}
			dry := c.Bool("dry-run")
			confirm := ""
			if !dry {
				if !c.Bool("same-provider-same-subjects") {
					return fmt.Errorf("refusing to rewrite without --same-provider-same-subjects: only the operator knows the new issuer gives each person the same subject (run with --dry-run to count first)")
				}
				if err := confirmDestructive(c, from, "move every OIDC sign-in at"); err != nil {
					return err
				}
				confirm = oidcSameSubjects
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			res, err := cl.RewriteOIDCIssuer(ctx, from, confirm, dry)
			if err != nil {
				return err
			}
			return printOIDCRewrite(c, res)
		},
	}
}

func printOIDCRewrite(c *cli.Command, res *adminclient.OIDCRewriteResult) error {
	w := outWriter(c)
	if c.Bool("json") {
		return json.NewEncoder(w).Encode(res)
	}
	if res.DryRun {
		fmt.Fprintf(w, "dry run: %d identities (%d users) at %s would move to %s\n", res.Identities, res.Users, res.From, res.To)
		return nil
	}
	okf(c, "moved %d identities (%d users) and %d emails from %s to %s", res.Identities, res.Users, res.Emails, res.From, res.To)
	return nil
}
