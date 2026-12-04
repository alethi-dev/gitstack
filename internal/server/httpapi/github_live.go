package httpapi

import (
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

// The GitHub settings a running server can change: the sign-in client,
// the webhook secret and the App's mode and slug. Boot sets them from env
// (WithGitHubOAuth, WithGitHubInbound, the config), and SetGitHub replaces
// them when the setup wizard stores a GitHub App
// (docs/design/2026-11-11-setup-wizard.md), so they are read through these
// accessors, under ghMu.

// GitHubLive is what SetGitHub installs.
type GitHubLive struct {
	// OAuth and OAuthClient are GitHub sign-in's; a nil client turns it
	// off.
	OAuth       githuboauth.Config
	OAuthClient githuboauth.Client
	// WebhookSecret verifies /hooks/github; "" turns the receiver off.
	WebhookSecret string
	// AppMode and AppSlug are the App's (config.GitHubAppConfig).
	AppMode string
	AppSlug string
}

// SetGitHub installs l. The pending sign-ins (ghStates) are kept.
func (s *Server) SetGitHub(l GitHubLive) {
	s.ghMu.Lock()
	defer s.ghMu.Unlock()
	s.ghConfig, s.ghClient = l.OAuth, l.OAuthClient
	s.ghWebhookSecret = l.WebhookSecret
	s.ghApp = &githubAppLive{mode: l.AppMode, slug: l.AppSlug}
}

// githubAppLive is the App's mode and slug once SetGitHub ran; before,
// they are the config's.
type githubAppLive struct{ mode, slug string }

// oauthClient is GitHub sign-in's client, nil when it is off.
func (s *Server) oauthClient() githuboauth.Client {
	s.ghMu.RLock()
	defer s.ghMu.RUnlock()
	return s.ghClient
}

// oauthConfig is GitHub sign-in's config.
func (s *Server) oauthConfig() githuboauth.Config {
	s.ghMu.RLock()
	defer s.ghMu.RUnlock()
	return s.ghConfig
}

// webhookSecret is the GitHub App's webhook secret, "" when unset.
func (s *Server) webhookSecret() string {
	s.ghMu.RLock()
	defer s.ghMu.RUnlock()
	return s.ghWebhookSecret
}

// appMode is the GitHub App's mode: "", "local" or "github".
func (s *Server) appMode() string {
	s.ghMu.RLock()
	defer s.ghMu.RUnlock()
	if s.ghApp != nil {
		return s.ghApp.mode
	}
	if s.cfg == nil {
		return ""
	}
	return s.cfg.GitHubApp.Mode
}

// appSlug is the GitHub App's slug, "" when unset.
func (s *Server) appSlug() string {
	s.ghMu.RLock()
	defer s.ghMu.RUnlock()
	if s.ghApp != nil {
		return s.ghApp.slug
	}
	if s.cfg == nil {
		return ""
	}
	return s.cfg.GitHubApp.Slug
}

// signupMode is who may sign up without an invite: the stored setting,
// which GITSTACK_SIGNUP_MODE decides when set, else closed. Without a
// settings store (a test) it is the config's.
func (s *Server) signupMode() string {
	if s.serverSettings != nil {
		m, _ := s.serverSettings.SignupMode()
		return m
	}
	if s.cfg != nil {
		return s.cfg.Auth.SignupMode
	}
	return ""
}

// WithServerSettings wires the stored server settings (internal/server/settings).
func (s *Server) WithServerSettings(st *settings.Store) { s.serverSettings = st }

// GitHubNow is whether GitHub sign-in is on and the App's mode, as the
// server runs now: for the HTML pages, which show GitHub's controls only
// while it is.
func (s *Server) GitHubNow() (signIn bool, appMode string) {
	return s.oauthClient() != nil, s.appMode()
}
