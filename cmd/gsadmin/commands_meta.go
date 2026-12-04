package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

func versionCommand() *cli.Command {
	return &cli.Command{
		Name:   "version",
		Usage:  "Print version and build metadata",
		Action: versionAction,
	}
}

func versionAction(_ context.Context, c *cli.Command) error {
	w := c.Root().Writer
	if w == nil {
		w = os.Stdout
	}
	_, err := fmt.Fprintf(w, "gsadmin %s\ncommit: %s\nbuilt: %s\nbuilt-by: %s\ngo: %s\nplatform: %s\n",
		buildinfo.Version,
		buildinfo.Commit,
		buildinfo.Date,
		buildinfo.BuiltBy,
		buildinfo.GoVersion(),
		buildinfo.Platform(),
	)
	return err
}

// envCommand prints the resolved environment and how it will be reached,
// redacting secrets. Useful for confirming --env selection before running a
// real query.
func envCommand() *cli.Command {
	return &cli.Command{
		Name:  "env",
		Usage: "Show the resolved environment and how it will be reached",
		Action: func(ctx context.Context, c *cli.Command) error {
			name, env, err := resolveEnv(ctx, c)
			if err != nil {
				return err
			}
			w := c.Root().Writer
			if w == nil {
				w = os.Stdout
			}
			fmt.Fprintf(w, "env:      %s\n", name)
			fmt.Fprintf(w, "server:   %s\n", orNone(env.Server))
			fmt.Fprintf(w, "token:    %s\n", setOrUnset(env.Token != ""))
			if env.PostHogProject != "" && env.PostHogKey != "" {
				fmt.Fprintf(w, "posthog:  configured (project %s)\n", env.PostHogProject)
			} else {
				fmt.Fprintf(w, "posthog:  not configured\n")
			}
			return nil
		},
	}
}

func orNone(s string) string {
	if s == "" {
		return "(not set)"
	}
	return s
}

func setOrUnset(set bool) string {
	if set {
		return "set (redacted)"
	}
	return "(not set)"
}
