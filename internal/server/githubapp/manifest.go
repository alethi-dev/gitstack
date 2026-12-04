package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// The GitHub App manifest the setup wizard registers
// (docs/design/2026-11-11-setup-wizard.md, "Connect GitHub"). The
// permissions and events are the ones docs/operations/github-app.md lists
// for an app made by hand; keep the two in step.

// ManifestPermissions are the app's permissions.
var ManifestPermissions = map[string]string{
	// Repository
	"metadata":       "read",
	"contents":       "write",
	"administration": "write",
	"workflows":      "write",
	"issues":         "write",
	"pull_requests":  "write",
	"checks":         "read",
	"statuses":       "read",
	"actions":        "write",
	// Organization
	"members": "read",
	// Account
	"email_addresses": "read",
}

// ManifestEvents are the webhook events the app subscribes to.
var ManifestEvents = []string{
	"issues", "issue_comment", "pull_request", "pull_request_review", "pull_request_review_comment",
	"check_run", "check_suite", "status",
	"push",
	"repository_ruleset", "branch_protection_rule", "branch_protection_configuration",
	// A member leaving a GitHub org (needs Members). No event fires for a role change.
	"organization",
	// A repository renamed or transferred on GitHub: the link follows it
	// (needs only Metadata).
	"repository",
}

// Manifest is the JSON GitHub's new-app page takes.
type Manifest struct {
	Name                  string            `json:"name"`
	URL                   string            `json:"url"`
	HookAttributes        hookAttributes    `json:"hook_attributes"`
	RedirectURL           string            `json:"redirect_url"`
	CallbackURLs          []string          `json:"callback_urls"`
	SetupURL              string            `json:"setup_url"`
	Public                bool              `json:"public"`
	DefaultPermissions    map[string]string `json:"default_permissions"`
	DefaultEvents         []string          `json:"default_events"`
	RequestOAuthOnInstall bool              `json:"request_oauth_on_install"`
	SetupOnUpdate         bool              `json:"setup_on_update"`
}

type hookAttributes struct {
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// NewManifest is the manifest of an app named name for the server at
// publicURL (no trailing slash). redirectPath is where GitHub sends the
// browser back with the conversion code.
func NewManifest(name, publicURL, redirectPath string) Manifest {
	return Manifest{
		Name:           name,
		URL:            publicURL,
		HookAttributes: hookAttributes{URL: publicURL + "/hooks/github", Active: true},
		RedirectURL:    publicURL + redirectPath,
		// GitHub sign-in and Connect GitHub both come back through the
		// app's OAuth client.
		CallbackURLs:       []string{publicURL + "/auth/github/callback", publicURL + "/github/app/user/callback"},
		SetupURL:           publicURL + "/github/install/callback",
		Public:             false,
		DefaultPermissions: ManifestPermissions,
		DefaultEvents:      ManifestEvents,
	}
}

// JSON is the manifest as the form field GitHub reads.
func (m Manifest) JSON() string {
	b, _ := json.Marshal(m)
	return string(b)
}

// NewAppURL is GitHub's page that registers a manifest, for the user's own
// account (org "") or an organization's, with state echoed back.
func NewAppURL(webBase, org, state string) string {
	base := strings.TrimRight(webBase, "/")
	p := base + "/settings/apps/new"
	if org != "" {
		p = base + "/organizations/" + url.PathEscape(org) + "/settings/apps/new"
	}
	return p + "?state=" + url.QueryEscape(state)
}

// ManifestApp is what GitHub's manifest conversion answers: the new App
// and its credentials.
type ManifestApp struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	Owner         struct {
		Login   string `json:"login"`
		HTMLURL string `json:"html_url"`
	} `json:"owner"`
}

// ConvertManifest trades the code GitHub's new-app page sent back for the
// App it made (POST /app-manifests/{code}/conversions, no credentials). A
// code is good once, for an hour.
func ConvertManifest(ctx context.Context, client *http.Client, apiBase, code string) (ManifestApp, error) {
	if client == nil {
		client = http.DefaultClient
	}
	u := strings.TrimRight(apiBase, "/") + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return ManifestApp{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return ManifestApp{}, fmt.Errorf("github manifest conversion: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ManifestApp{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		return ManifestApp{}, fmt.Errorf("github manifest conversion: status %d", resp.StatusCode)
	}
	var app ManifestApp
	if err := json.Unmarshal(body, &app); err != nil {
		return ManifestApp{}, fmt.Errorf("github manifest conversion: %w", err)
	}
	if app.ID <= 0 || app.Slug == "" || app.PEM == "" || app.ClientID == "" || app.ClientSecret == "" || app.WebhookSecret == "" {
		return ManifestApp{}, fmt.Errorf("github manifest conversion: incomplete answer")
	}
	return app, nil
}

// ManifestName is a new App's name for the server at publicURL: GitHub
// needs it unique across GitHub and at most 34 characters, so it carries
// the server's host.
func ManifestName(publicURL string) string {
	host := publicURL
	if u, err := url.Parse(publicURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	name := "GitStack " + host
	if len(name) > 34 {
		name = name[:34]
	}
	return strings.TrimSpace(name)
}
