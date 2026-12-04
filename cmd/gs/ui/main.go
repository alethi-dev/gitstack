// Package ui wires the `gs ui` subcommand, which opens the configured
// gitstack-server in the system browser.
package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// Command returns the `gs ui` subcommand. Only flag: --no-browser
// (skip the OS browser-open; print the URL only).
func Command() *cli.Command {
	return &cli.Command{
		Name:  "ui",
		Usage: "Open the configured gitstack-server UI in your browser",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "no-browser", Usage: "print the URL but don't launch the browser"},
		},
		Action: run,
	}
}

func run(ctx context.Context, c *cli.Command) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load gs config (run `gs login` first?): %w", err)
	}
	url := cfg.Server
	fmt.Fprintf(os.Stderr, "Opening %s\n", url)
	if c.Bool("no-browser") {
		return nil
	}
	return OpenBrowser(ctx, url)
}

// OpenBrowser opens url in the system browser. Having no opener is not an
// error: the caller prints the URL.
func OpenBrowser(_ context.Context, url string) error {
	name, args := openerCommand(runtime.GOOS, url)
	if _, err := exec.LookPath(name); err != nil {
		// Not having a browser opener is non-fatal — the URL is
		// already on stderr and the user can copy/paste it.
		fmt.Fprintf(os.Stderr, "(no %s on PATH; copy the URL above)\n", name)
		return nil
	}
	return exec.Command(name, args...).Start()
}

// openerCommand returns the program and arguments that open url on goos.
// Windows does not go through `cmd /c start`: cmd.exe parses & | ^ < > and
// %VAR% in the URL, so a URL's query could start another command.
// rundll32 takes the URL as one argument with no shell parsing.
func openerCommand(goos, url string) (name string, args []string) {
	switch goos {
	case "darwin":
		return "open", []string{url}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		return "xdg-open", []string{url}
	}
}
