// Command gsadmin is the GitStack operator CLI: it reads and administers a
// running environment's repo state, server/identity state, and the
// error/event history that flows to PostHog. Privileged calls pass the
// server's requireAdmin gate; the auth boundary is the admin token, not the
// binary.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/grindlemire/graft"
	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
	"github.com/alethi-dev/gitstack/internal/gsadmin/confignode"
	"github.com/alethi-dev/gitstack/internal/log"
)

func main() {
	log.Init()
	cmd := newCommand()
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "gsadmin: %s\n", cleanText(err.Error()))
		os.Exit(1)
	}
}

// globalFlags are defined on the root command. urfave/cli v3 treats flags as
// persistent by default, so subcommands read them with c.String("env") whether
// the flag appears before or after the subcommand name.
func globalFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "env", Usage: "environment to target (from ~/.config/gsadmin/config.toml)"},
		&cli.BoolFlag{Name: "json", Usage: "emit JSON instead of human-readable tables"},
	}
}

func newCommand() *cli.Command {
	return &cli.Command{
		Name:    "gsadmin",
		Usage:   "GitStack operator CLI",
		Version: buildinfo.Version,
		Flags:   globalFlags(),
		Commands: []*cli.Command{
			versionCommand(),
			envCommand(),
			loginCommand(),
			statusCommand(),
			reposCommand(),
			repoCommand(),
			usersCommand(),
			userCommand(),
			invitesCommand(),
			orgCommand(),
			planCommand(),
			billingCommand(),
			webhooksCommand(),
			feedbackCommand(),
			errorsCommand(),
			eventsCommand(),
			auditCommand(),
			demoCommand(),
			activityCommand(),
			storageCommand(),
			rewriteCommand(),
			reviewsCommand(),
			oidcCommand(),
		},
	}
}

// loadFile hydrates the gsadmin config via the cached graft node.
func loadFile(ctx context.Context) (*config.File, error) {
	out, _, err := graft.ExecuteFor[confignode.Output](ctx)
	if err != nil {
		return nil, err
	}
	return out.File, nil
}

// resolveEnv loads the config and resolves the --env selection (falling back
// to default_env / the sole env) into a concrete environment.
func resolveEnv(ctx context.Context, c *cli.Command) (string, config.Env, error) {
	f, err := loadFile(ctx)
	if err != nil {
		return "", config.Env{}, err
	}
	return f.Resolve(c.String("env"))
}
