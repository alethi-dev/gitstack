package server

import "net/http"

// GitHubLiveState is the GitHub the server runs with now (Options.GitHubLive).
type GitHubLiveState struct {
	// SignIn is whether GitHub sign-in is on.
	SignIn bool
	// AppMode is the GitHub App's mode: "", "local" or "github".
	AppMode string
}

// githubSignInOn is Options.GitHubOAuthEnabled, live when GitHubLive is set.
func (s *Server) githubSignInOn() bool {
	if s.opts.GitHubLive != nil {
		return s.opts.GitHubLive().SignIn
	}
	return s.opts.GitHubOAuthEnabled
}

// githubAppOn is Options.GitHubAppEnabled, live when GitHubLive is set.
func (s *Server) githubAppOn() bool {
	if s.opts.GitHubLive != nil {
		return s.opts.GitHubLive().AppMode != ""
	}
	return s.opts.GitHubAppEnabled
}

// githubAppMode is Options.GitHubAppMode, live when GitHubLive is set.
func (s *Server) githubAppMode() string {
	if s.opts.GitHubLive != nil {
		return s.opts.GitHubLive().AppMode
	}
	return s.opts.GitHubAppMode
}

// setupOpen is Options.SetupOpen: the server has no users, so the setup
// wizard is the only page.
func (s *Server) setupOpen(r *http.Request) bool {
	return s.opts.SetupOpen != nil && s.opts.SetupOpen(r)
}
