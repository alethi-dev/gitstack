package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

// settingsCommand is `gitstack-server settings`: the server settings an
// admin stores in the app (internal/server/settings), for when the app
// cannot reach them.
func settingsCommand() *cli.Command {
	return &cli.Command{
		Name:  "settings",
		Usage: "The server settings stored in the database",
		Commands: []*cli.Command{
			{
				Name: "forget-github",
				Usage: "Remove the GitHub App stored in the database, for a server whose GITSTACK_SECRET_KEY is lost. " +
					"Needs no secret key; safe with the server up or down",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "yes", Usage: "remove without asking"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					// Only the database's address: the rest of the config
					// refuses to load without GITSTACK_SECRET_KEY, and the
					// command is for a server that lost it.
					app, err := config.AppDBFromEnv()
					if err != nil {
						return fmt.Errorf("runtime config: %w", err)
					}
					if app.ConfigError != "" {
						return errors.New(app.ConfigError)
					}
					return forgetGitHubAction(ctx, app.DatabaseURL, c.Bool("yes"), os.Stdin, os.Stdout)
				},
			},
		},
	}
}

// forgetGitHubAction removes the stored GitHub App's settings from the app
// database at url, after asking on in unless yes, and says on out what it
// removed and what the server does next. The removal is audited as
// settings.forget_github.
func forgetGitHubAction(ctx context.Context, url string, yes bool, in io.Reader, out io.Writer) error {
	sqlDB, err := db.Open(ctx, url, db.Options{AppName: db.AppNameCLI})
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer sqlDB.Close()
	rows, err := settings.StoredRows(ctx, sqlDB)
	if err != nil {
		return err
	}
	var app []settings.Row
	var otherSealed []string
	values := map[settings.Name]string{}
	for _, r := range rows {
		switch {
		case slices.Contains(settings.GitHubAppSettings, r.Name):
			app = append(app, r)
			values[r.Name] = r.Value
		case r.Sealed:
			otherSealed = append(otherSealed, string(r.Name))
		}
	}
	// Sealed rows of any other setting do not open without the key
	// either, and the server waits on them too: say so, whatever happens
	// to the App.
	defer func() {
		if len(otherSealed) > 0 {
			fmt.Fprintf(out, "warning: other sealed settings are stored (%s). They do not open without the key either, and the server waits on them too.\n",
				strings.Join(otherSealed, ", "))
		}
	}()
	if len(app) == 0 {
		fmt.Fprintln(out, "No GitHub App is stored in the database; nothing to remove.")
		return nil
	}

	what := "a GitHub App"
	if name := values[settings.GitHubAppName]; name != "" {
		what = fmt.Sprintf("the GitHub App %q", name)
	}
	page := values[settings.GitHubAppURL]
	if page != "" {
		what += " (" + page + ")"
	}
	fmt.Fprintf(out, "The database stores %s in %d settings:\n", what, len(app))
	for _, r := range app {
		if r.Sealed {
			fmt.Fprintf(out, "  %s (sealed)\n", r.Name)
		} else {
			fmt.Fprintf(out, "  %s\n", r.Name)
		}
	}
	if !yes {
		fmt.Fprintln(out, "Until a GitHub App is connected again, GitHub sign-in through it, imports and mirroring stop.")
		fmt.Fprint(out, "Remove them? [y/N] ")
		answer, _ := bufio.NewReader(in).ReadString('\n')
		fmt.Fprintln(out)
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("not confirmed: nothing removed (--yes removes without asking)")
		}
	}

	removed, err := settings.ForgetGitHubApp(ctx, sqlDB)
	if err != nil {
		return err
	}
	names := make([]string, len(removed))
	for i, n := range removed {
		names[i] = string(n)
	}
	if err := adminstate.NewAuditWriter(sqlDB).Write(ctx, adminstate.AuditRecord{
		Action: "settings.forget_github", TargetType: "server_settings", TargetID: "github_app",
		Args: map[string]any{"removed": names, "app_url": page},
	}); err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed %d settings: %s.\n", len(removed), strings.Join(names, ", "))
	fmt.Fprintln(out, "A server waiting on these settings starts serving within a few seconds. One already serving keeps the App it loaded until it restarts.")
	if page != "" {
		fmt.Fprintf(out, "The App itself is still on GitHub (%s): delete it there, then connect a new one on the admin page (/admin/server#github).\n", page)
	} else {
		fmt.Fprintln(out, "The App itself is still on GitHub: delete it there, then connect a new one on the admin page (/admin/server#github).")
	}
	return nil
}
