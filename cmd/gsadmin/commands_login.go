package main

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/login"
	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
)

func loginCommand() *cli.Command {
	return &cli.Command{
		Name:  "login",
		Usage: "Authenticate to an environment and store its admin token",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "server", Usage: "server URL (defaults to the environment's configured server)"},
			&cli.StringFlag{Name: "device-name", Usage: "device label (default: <hostname>-gsadmin)"},
		},
		Action: runLogin,
	}
}

func runLogin(ctx context.Context, c *cli.Command) error {
	name := c.String("env")
	if name == "" {
		return fmt.Errorf("pass --env <name> to choose which environment to log in to")
	}
	file, err := config.Load()
	if err != nil {
		return err
	}
	env := file.Envs[name] // zero value when the env is new
	server := c.String("server")
	if server == "" {
		server = env.Server
	}
	if server == "" {
		return fmt.Errorf("environment %q has no server; pass --server <url>", name)
	}

	normServer, token, _, err := login.Handshake(server, deviceName(c))
	if err != nil {
		return err
	}

	path, err := persistEnvToken(file, name, normServer, token)
	if err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "logged in to %q (%s); token stored in %s\n", name, normServer, path)
	return nil
}

// deviceName returns the device label: --device-name, else <hostname>-gsadmin.
func deviceName(c *cli.Command) string {
	if n := c.String("device-name"); n != "" {
		return n
	}
	h, _ := os.Hostname()
	if h == "" {
		h = "cli"
	}
	return h + "-gsadmin"
}

// persistEnvToken writes the server+token into the named environment of file,
// preserving any other fields (posthog), seeds default_env when
// unset, saves to disk, and returns the config path. Factored out so the
// config-mutation logic is unit-testable without a live handshake.
func persistEnvToken(file *config.File, name, server, token string) (string, error) {
	if file.Envs == nil {
		file.Envs = map[string]config.Env{}
	}
	env := file.Envs[name]
	env.Server = server
	env.Token = token
	file.Envs[name] = env
	if file.DefaultEnv == "" {
		file.DefaultEnv = name
	}
	if err := config.Save(file); err != nil {
		return "", err
	}
	path, _ := config.Path()
	return path, nil
}
