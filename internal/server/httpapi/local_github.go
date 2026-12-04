package httpapi

import (
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
)

// UseLocalGitHubOAuth turns GitHub sign-in on against the sandbox's
// stand-in for GitHub (githuboauth/fakegithub) instead of github.com: the
// stand-in's authorize page is served under fakegithub.Path, ahead of the
// router and its middleware, and the server's code exchange and API calls
// reach it in-process. cfg is the sign-in's config; its client and callback
// are the stand-in's app. The serve node calls it only for
// GITSTACK_GH_OAUTH_MODE=local, which needs dev login; the browser e2e
// calls it directly. A config with no absolute callback URL is an error.
func (s *Server) UseLocalGitHubOAuth(cfg githuboauth.Config, accounts []fakegithub.Account, states *githuboauth.PendingStore) (*fakegithub.GitHub, error) {
	gh, err := fakegithub.New(fakegithub.Options{
		ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, CallbackURL: cfg.CallbackURL, Accounts: accounts,
	})
	if err != nil {
		return nil, err
	}
	cfg.ClientID, cfg.ClientSecret = gh.ClientID(), gh.ClientSecret()
	cfg.Endpoints = gh.Endpoints()
	s.WithGitHubOAuth(cfg, githuboauth.NewClient(cfg), states)
	s.localGitHub = gh.Handler()
	return gh, nil
}

// withLocalGitHub serves the stand-in's paths from gh and the rest from
// next.
func withLocalGitHub(gh, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fakegithub.Path || strings.HasPrefix(r.URL.Path, fakegithub.Path+"/") {
			gh.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
