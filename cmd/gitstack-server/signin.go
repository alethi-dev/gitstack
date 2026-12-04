package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

// signInMethods is which sign-in methods a server with these settings
// offers (docs/design/2026-11-01-sign-in.md, "GitHub sign-in optional,
// Connect GitHub separate"), decided as the httpapi node decides them:
// passkeys when the operator's public URL can have a relying party, GitHub
// when its OAuth app is configured or a GitHub App connected in Admin >
// Server brings one, the OIDC provider when GITSTACK_OIDC_* name one, and
// dev login with GITSTACK_DEV_AUTH.
type signInMethods struct {
	// Names are the methods in the order the sign-in page lists them.
	Names []string
	// PasskeysOff is why passkeys are not offered, nil when they are.
	PasskeysOff error
	// StoredOff is why the stored settings could not be read for a GitHub
	// App connected in Admin > Server, nil when they were read or were not
	// needed.
	StoredOff error
}

// signInMethodsFor reads cfg's sign-in methods. storedGitHub is whether a
// GitHub App connected in Admin > Server signs people in with GitHub
// (storedGitHubSignIn), which env alone does not show.
func signInMethodsFor(cfg *config.Config, storedGitHub bool) signInMethods {
	var m signInMethods
	if m.PasskeysOff = passkeys.Check(cfg.CanonicalPublicURL); m.PasskeysOff == nil {
		m.Names = append(m.Names, methods.Passkey)
	}
	if cfg.GitHubOAuth.ClientID != "" || storedGitHub {
		m.Names = append(m.Names, methods.GitHub)
	}
	if cfg.OIDC.Enabled() {
		m.Names = append(m.Names, methods.OIDC)
	}
	if cfg.Auth.DevAuth {
		m.Names = append(m.Names, methods.Dev)
	}
	return m
}

// serverSignInMethods is cfg's sign-in methods as serve and check-config
// find them before the server is wired: env's, and when env gives none, a
// GitHub App connected in Admin > Server (readStoredSettings). It reads
// the stored settings only when env gives no method, so a server env
// configures starts whatever its database is doing.
func serverSignInMethods(ctx context.Context, cfg *config.Config, secretKey string) signInMethods {
	m := signInMethodsFor(cfg, false)
	if len(m.Names) > 0 {
		return m
	}
	st, err := readStoredSettings(ctx, cfg, secretKey)
	if err != nil {
		m.StoredOff = err
		return m
	}
	stored, err := storedGitHubSignIn(cfg, st)
	if err != nil {
		m.StoredOff = err
		return m
	}
	return signInMethodsFor(cfg, stored)
}

// readStoredSettings is the settings Admin > Server stored, sealed under
// secretKey, read once from the app database on a pool of its own: the
// server loads them behind its ready gate, after its startup checks have
// decided.
func readStoredSettings(ctx context.Context, cfg *config.Config, secretKey string) (*settings.Store, error) {
	if cfg.AppDB.ConfigError != "" {
		return nil, errors.New(cfg.AppDB.ConfigError)
	}
	sqlDB, err := db.Connect(cfg.AppDB.DatabaseURL, db.Options{AppName: db.AppNameCLI, MaxConns: 2})
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()
	return loadSettings(ctx, sqlDB, secretKey)
}

// loadSettings is the settings stored in the app database sqlDB. A
// database no server has migrated yet has no settings table, and so
// stores none: its store answers from env alone.
func loadSettings(ctx context.Context, sqlDB *sql.DB, secretKey string) (*settings.Store, error) {
	st, err := settings.New(sqlDB, secretKey, settings.Options{})
	if err != nil {
		return nil, err
	}
	if err := st.Load(ctx); err != nil {
		if db.IsUndefinedTable(err) {
			return st, nil
		}
		return nil, err
	}
	return st, nil
}

// storedGitHubSignIn reports whether a GitHub App connected in Admin >
// Server signs people in with GitHub, by the settings st: the server gives
// the App's OAuth client to GitHub sign-in when env names none
// (settings.Store.GitHub), once the App builds (applyStoredGitHub in the
// httpapi node).
func storedGitHubSignIn(cfg *config.Config, st *settings.Store) (bool, error) {
	app, oauth := st.GitHub(cfg.GitHubApp, cfg.GitHubOAuth)
	if oauth.ClientID == "" || oauth.ClientSecret == "" {
		return false, nil
	}
	if _, err := githubapp.NewProvider(app); err != nil {
		return false, fmt.Errorf("the stored GitHub App is not usable: %w", err)
	}
	return true, nil
}

// errNoSignInMethod is a server no one could sign in to. Its message names
// the fixes (the plan's "four fixes", and dev login for local work).
var errNoSignInMethod = errors.New("no_sign_in_method: no sign-in method is usable. Configure one of: " +
	"GitHub sign-in (GITSTACK_GH_CLIENT_ID, GITSTACK_GH_CLIENT_SECRET, GITSTACK_GH_CALLBACK_URL, or a GitHub App connected in Admin > Server); " +
	"an OIDC provider (GITSTACK_OIDC_ISSUER, GITSTACK_OIDC_CLIENT_ID); " +
	"passkeys, with GITSTACK_PUBLIC_URL on https and a domain name, for example behind a proxy that gives the server a name and TLS; " +
	"passkeys over an SSH tunnel, with GITSTACK_PUBLIC_URL=http://localhost:<port>; " +
	"or GITSTACK_DEV_AUTH=true for local development")

// requireAuthConfigured refuses to start a server no one could sign in
// to: one whose methods m (serverSignInMethods) are none. Any one method
// is enough; GitHub is not required. The recovery login link does not
// give such a server a way in: its session can only add a method the
// server offers. Admin > Server can connect a GitHub App, which then
// counts, but reaching that page takes an admin who can sign in; so for a
// server with none, every way in is a setting and a restart, which this
// refusal names. It refuses rather than serving the sign-in page's setup
// error.
func requireAuthConfigured(cfg *config.Config, m signInMethods) error {
	if len(m.Names) > 0 {
		return nil
	}
	msg := errNoSignInMethod.Error()
	if cfg.CanonicalPublicURL != "" && m.PasskeysOff != nil {
		msg += " (passkeys are off for GITSTACK_PUBLIC_URL: " + strings.TrimPrefix(m.PasskeysOff.Error(), "passkeys: ") + ")"
	}
	if m.StoredOff != nil {
		msg += " (a GitHub App connected in Admin > Server could not be read: " + m.StoredOff.Error() + ")"
	}
	return errors.New(msg)
}

// signInWarning is why the sign-in settings deserve a look, "" when they
// do not: passkeys are the only one of methods m and passkey signup is
// off, so no account can be created on the server. Boot logs it and check-config
// prints it; neither refuses, since existing accounts can still sign in.
func signInWarning(cfg *config.Config, m signInMethods) string {
	if len(m.Names) == 1 && m.Names[0] == methods.Passkey && !cfg.Auth.PasskeySignup {
		return "passkeys are the only sign-in method and GITSTACK_PASSKEY_SIGNUP is off: only accounts that already have a passkey can sign in, and no account can be created"
	}
	return ""
}
