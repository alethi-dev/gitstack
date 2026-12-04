package githuboauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/oauth2"
	githuboauth2 "golang.org/x/oauth2/github"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Client is the OAuth-side surface that HandleCallback consumes. The
// production impl wraps golang.org/x/oauth2/github. Tests inject a fake.
type Client interface {
	// Exchange swaps an OAuth authorization code for a bearer token.
	Exchange(ctx context.Context, code string) (string, error)
	// GetUser calls GitHub's GET /user and /user/emails using the
	// supplied access token and returns the canonical users.GitHubProfile,
	// with every verified email GitHub lists in VerifiedEmails.
	GetUser(ctx context.Context, accessToken string) (users.GitHubProfile, error)
}

// httpClient is the default Client implementation.
type httpClient struct {
	cfg   Config
	oauth *oauth2.Config
	httpc *http.Client
	// api is the REST API's root; "" is api.github.com.
	api string
}

// NewClient returns the production Client for cfg.
func NewClient(cfg Config) Client {
	// Endpoints count only as a whole, so a partial set never sends
	// github.com's traffic through another transport.
	endpoint, base, api := githuboauth2.Endpoint, http.DefaultTransport, ""
	if e := cfg.Endpoints; e.custom() {
		endpoint = oauth2.Endpoint{AuthURL: cfg.AuthorizeURL(), TokenURL: e.TokenURL, AuthStyle: oauth2.AuthStyleInParams}
		api = e.APIBaseURL
		if e.Transport != nil {
			base = e.Transport
		}
	}
	return &httpClient{
		cfg: cfg,
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.CallbackURL,
			Scopes:       []string{"read:user", "user:email"},
			Endpoint:     endpoint,
		},
		// otelhttp makes each call to GitHub a span under the request span;
		// a no-op until telemetry.New installs a tracer provider.
		httpc: &http.Client{Transport: otelhttp.NewTransport(base)},
		api:   api,
	}
}

// apiURL is the API's address for path.
func (c *httpClient) apiURL(path string) string {
	if c.api == "" {
		return githubAPIBaseURL + path
	}
	return c.api + path
}

func (c *httpClient) Exchange(ctx context.Context, code string) (string, error) {
	// The code exchange goes through httpc too, so it is traced.
	tok, err := c.oauth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, c.httpc), code)
	if err != nil {
		return "", fmt.Errorf("oauth exchange: %w", err)
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("oauth exchange: empty access token")
	}
	return tok.AccessToken, nil
}

func (c *httpClient) GetUser(ctx context.Context, accessToken string) (users.GitHubProfile, error) {
	type ghUser struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		Name      string `json:"name"`
		Email     string `json:"email"`
		AvatarURL string `json:"avatar_url"`
	}

	// GET /user
	req, err := http.NewRequestWithContext(ctx, "GET", c.apiURL("/user"), nil)
	if err != nil {
		return users.GitHubProfile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.httpc.Do(req)
	if err != nil {
		return users.GitHubProfile{}, fmt.Errorf("GET /user: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return users.GitHubProfile{}, fmt.Errorf("GET /user: status %d", resp.StatusCode)
	}
	var u ghUser
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return users.GitHubProfile{}, fmt.Errorf("decode /user: %w", err)
	}
	if u.Login == "" || u.ID == 0 {
		return users.GitHubProfile{}, fmt.Errorf("github profile invalid: id=%d login=%q", u.ID, u.Login)
	}
	email := u.Email

	// GET /user/emails lists every email on the account, private ones
	// included (the user:email scope). The verified ones become the user's
	// GitHub emails; when the public email is empty (the common case for
	// users with only private emails), the primary verified one is the
	// account email. A failed read leaves VerifiedEmails nil, so the
	// stored list is kept rather than emptied.
	var verified []string
	if emails, err := c.getEmails(ctx, accessToken); err != nil {
		log.WarnContext(ctx, "github oauth: read /user/emails", "github_login", u.Login, "err", err)
	} else {
		verified = []string{}
		for _, e := range emails {
			if !e.Verified {
				continue
			}
			verified = append(verified, e.Email)
			if email == "" && e.Primary {
				email = e.Email
			}
		}
	}

	display := u.Name
	if display == "" {
		display = u.Login
	}
	return users.GitHubProfile{
		ID:          u.ID,
		Login:       u.Login,
		Email:       email,
		DisplayName: display,
		AvatarURL:   u.AvatarURL,

		VerifiedEmails: verified,
	}, nil
}

// ghEmail is one entry of GitHub's GET /user/emails.
type ghEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

// getEmails reads GET /user/emails with the user's access token.
func (c *httpClient) getEmails(ctx context.Context, accessToken string) ([]ghEmail, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.apiURL("/user/emails"), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /user/emails: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /user/emails: status %d", resp.StatusCode)
	}
	var emails []ghEmail
	if err := json.NewDecoder(resp.Body).Decode(&emails); err != nil {
		return nil, fmt.Errorf("decode /user/emails: %w", err)
	}
	return emails, nil
}
