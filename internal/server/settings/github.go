package settings

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// GitHubNames are the settings the GitHub App the setup wizard stored is
// made of: a change to any of them rebuilds what reads the App.
var GitHubNames = []Name{
	GitHubAppID, GitHubAppSlug, GitHubAppClientID, GitHubAppClientSecret,
	GitHubAppPrivateKey, GitHubAppWebhookSecret,
}

// GitHubAppSettings are every setting the stored GitHub App is kept in:
// GitHubNames and what the admin saw (its name, page and owner).
// Disconnecting the App removes them all, as does ForgetGitHubApp.
var GitHubAppSettings = append(slices.Clone(GitHubNames),
	GitHubAppName, GitHubAppURL, GitHubAppOwner, GitHubAppOwnerURL)

// Row is a setting's row as the database holds it. Value is "" for a
// sealed row: reading rows opens nothing, so it needs no key.
type Row struct {
	Name   Name
	Value  string
	Sealed bool
}

// StoredRows lists the stored settings' rows without opening any, for an
// operator command run with no GITSTACK_SECRET_KEY, or the wrong one.
func StoredRows(ctx context.Context, sqlDB *sql.DB) ([]Row, error) {
	rows, err := db.New(sqlDB).ListServerSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("settings: read: %w", err)
	}
	out := make([]Row, len(rows))
	for i, r := range rows {
		out[i] = Row{Name: Name(r.Name), Sealed: r.Sealed}
		if !r.Sealed {
			out[i].Value = r.Value
		}
	}
	return out, nil
}

// ForgetGitHubApp deletes the stored GitHub App's rows (GitHubAppSettings)
// in one transaction, with no key, and returns the names it deleted. It is
// the way back for a server whose GITSTACK_SECRET_KEY is lost: Load
// refuses the App's sealed rows (OpenError) until they are gone. A server
// already serving keeps the App it loaded until it restarts.
func ForgetGitHubApp(ctx context.Context, sqlDB *sql.DB) ([]Name, error) {
	var removed []Name
	err := db.Tx(ctx, sqlDB, func(q *db.Queries) error {
		removed = nil
		rows, err := q.ListServerSettings(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if !slices.Contains(GitHubAppSettings, Name(r.Name)) {
				continue
			}
			if err := q.DeleteServerSetting(ctx, r.Name); err != nil {
				return err
			}
			removed = append(removed, Name(r.Name))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("settings: forget the GitHub App: %w", err)
	}
	return removed, nil
}

// HasStoredGitHubApp reports whether the setup wizard stored a GitHub App.
func (s *Store) HasStoredGitHubApp() bool {
	_, src := s.Get(GitHubAppID)
	return src == Stored
}

// GitHub is the GitHub App and sign-in config the server runs with: env's
// (app, oauth) when env configures an App, else the App the setup wizard
// stored, whose OAuth client is also GitHub sign-in's unless env names a
// sign-in client of its own. The stored App is taken whole or not at all,
// so env and the store never mix into an App neither made.
func (s *Store) GitHub(app config.GitHubAppConfig, oauth config.GitHubOAuthConfig) (config.GitHubAppConfig, config.GitHubOAuthConfig) {
	if app.Mode != "" || !s.HasStoredGitHubApp() {
		return app, oauth
	}
	id, err := strconv.ParseInt(s.Value(GitHubAppID), 10, 64)
	if err != nil || id <= 0 {
		return app, oauth
	}
	app.Mode = "github"
	app.AppID = id
	app.Slug = s.Value(GitHubAppSlug)
	app.ClientID = s.Value(GitHubAppClientID)
	app.ClientSecret = s.Value(GitHubAppClientSecret)
	app.PrivateKey = s.Value(GitHubAppPrivateKey)
	app.PrivateKeyFile = ""
	app.WebhookSecret = s.Value(GitHubAppWebhookSecret)
	if oauth.ClientID == "" && oauth.Mode == "" {
		oauth.ClientID, oauth.ClientSecret = app.ClientID, app.ClientSecret
	}
	return app, oauth
}
