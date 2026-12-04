package githuboauth

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// Config carries the GitHub OAuth app credentials. Constructed in the
// serve graft node from config.Config.GitHubOAuth. Who may sign up is
// set in config.AuthConfig and the server settings.
type Config struct {
	ClientID     string
	ClientSecret string
	CallbackURL  string

	// Endpoints are where GitHub answers; the zero value is github.com.
	// Only the sandbox's stand-in (githuboauth/fakegithub) sets them,
	// and they count only with TokenURL set.
	Endpoints Endpoints
}

// Endpoints are GitHub's OAuth and API addresses.
type Endpoints struct {
	// AuthorizeURL is the page the browser is sent to.
	AuthorizeURL string
	// TokenURL is the code exchange.
	TokenURL string
	// APIBaseURL is the REST API's root, without a trailing slash.
	APIBaseURL string
	// Transport carries the code exchange and the API calls; nil is the
	// network.
	Transport http.RoundTripper
}

// The addresses of github.com.
const (
	githubAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubAPIBaseURL   = "https://api.github.com"
)

// custom reports whether e replaces github.com: only as a whole, with
// its token URL set.
func (e Endpoints) custom() bool { return e.TokenURL != "" }

// AuthorizeURL is the GitHub page a sign-in sends the browser to.
func (c Config) AuthorizeURL() string {
	if c.Endpoints.custom() && c.Endpoints.AuthorizeURL != "" {
		return c.Endpoints.AuthorizeURL
	}
	return githubAuthorizeURL
}

// ErrConfigInvalid is returned by Validate when any required field is
// missing or malformed.
var ErrConfigInvalid = errors.New("github_oauth config invalid")

// Validate returns ErrConfigInvalid wrapping a human-readable cause when
// the config is unusable. Called from the serve graft node at boot.
func (c Config) Validate() error {
	if c.ClientID == "" {
		return fmt.Errorf("%w: client_id is empty", ErrConfigInvalid)
	}
	if c.ClientSecret == "" {
		return fmt.Errorf("%w: client_secret is empty", ErrConfigInvalid)
	}
	if c.CallbackURL == "" {
		return fmt.Errorf("%w: callback_url is empty", ErrConfigInvalid)
	}
	u, err := url.Parse(c.CallbackURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%w: callback_url %q is not an absolute URL", ErrConfigInvalid, c.CallbackURL)
	}
	return nil
}
