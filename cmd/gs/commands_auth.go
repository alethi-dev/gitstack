package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/authcmd"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/login"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

func loginCommand() *cli.Command {
	return &cli.Command{
		Name:  "login",
		Usage: "Sign in to a gitstack server via browser handshake",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "server", Usage: "GitStack server URL", Value: config.DefaultServer},
			&cli.StringFlag{Name: "device-name", Usage: "device label (default: hostname)"},
			&cli.BoolFlag{Name: "agent", Usage: "mint an agent token: pushes and LGTMs made with it count as an agent's"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			if config.TokenFromEnv() {
				return fmt.Errorf("%s is set, so gs uses it instead of a stored login; unset it to sign in with gs login", config.TokenEnv)
			}
			name := c.String("device-name")
			if name == "" {
				h, _ := os.Hostname()
				if h == "" {
					h = "cli-device"
				}
				name = h
			}
			// The login target follows the same selection order as every
			// other command (--profile > GS_PROFILE > repo pin > global
			// default) but skips the existence check: login is how a
			// profile comes into being. With nothing selecting a profile
			// this overwrites the default profile, exactly as before
			// profiles existed.
			wd, err := os.Getwd()
			if err != nil {
				return err
			}
			target, err := config.ResolveProfileTarget(wd)
			if err != nil {
				return err
			}
			opts := []login.BrowserOption{}
			if target.Name != config.DefaultProfileName {
				fmt.Printf("Signing in to profile %q (via %s)\n", target.Name, target.Source)
				opts = append(opts, login.WithProfile(target.Name))
			}
			if c.Bool("agent") {
				opts = append(opts, login.WithAgent())
			}
			if err := login.BrowserHandshake(c.String("server"), name, opts...); err != nil {
				return err
			}
			// Inside a clone of this server, the repo keeps the profile
			// that just signed in, whatever the default becomes.
			if pinned, err := config.PinToServer(wd, target.Name); err != nil {
				fmt.Fprintf(os.Stderr, "gs: could not pin this repository to profile %s: %s\n", target.Name, render.Safe(err.Error()))
			} else if pinned {
				fmt.Fprintf(os.Stdout, "this repository now uses profile %s\n", target.Name)
			}
			return nil
		},
	}
}

func logoutCommand() *cli.Command {
	return &cli.Command{
		Name:  "logout",
		Usage: "Revoke all your device tokens and clear one profile's local config",
		Action: func(ctx context.Context, c *cli.Command) error {
			if config.TokenFromEnv() {
				return fmt.Errorf("%s is set, so gs uses it instead of a stored login; gs logout clears stored logins only. Unset %s first", config.TokenEnv, config.TokenEnv)
			}
			return login.Logout(c.String("profile"))
		},
	}
}

func authCommand() *cli.Command {
	return &cli.Command{
		Name:  "auth",
		Usage: "Manage auth profiles (multiple identities on one machine)",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List profiles: server, handle, the default, and which answers here",
				Action: func(ctx context.Context, c *cli.Command) error {
					wd, err := os.Getwd()
					if err != nil {
						return err
					}
					return authcmd.List(os.Stdout, wd)
				},
			},
			{
				Name:      "use",
				Usage:     "Select the default profile, or pin the current repo to one",
				ArgsUsage: "<profile>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "repo", Usage: "pin the current repository (machine-local, shared by its worktrees) instead of setting the global default"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() != 1 {
						return fmt.Errorf("usage: gs auth use <profile> [--repo]")
					}
					wd, err := os.Getwd()
					if err != nil {
						return err
					}
					return authcmd.Use(os.Stdout, wd, c.Args().First(), c.Bool("repo"))
				},
			},
			{
				Name:  "token",
				Usage: "Print the token gs would use here, for integrations (--json adds the server and profile)",
				Action: func(ctx context.Context, c *cli.Command) error {
					return authcmd.Token(os.Stdout, renderOptions(c).JSON)
				},
			},
			{
				Name:  "prune",
				Usage: "Remove gs credential helpers from your global git config for servers no profile uses",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "dry-run", Usage: "show what would be removed; remove nothing"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					return login.PruneCredentialHelpers(os.Stdout, c.Bool("dry-run"))
				},
			},
		},
	}
}

func whoamiCommand() *cli.Command {
	return &cli.Command{
		Name:  "whoami",
		Usage: "Print the current login summary (exits non-zero when signed out or the server rejects the token)",
		Action: func(ctx context.Context, c *cli.Command) error {
			return login.Status(os.Stdout, renderOptions(c).JSON)
		},
	}
}
