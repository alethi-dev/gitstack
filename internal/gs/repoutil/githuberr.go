package repoutil

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// GitHubAPIError is how gs shows a refused GitHub import or create: the
// server's message with its code, plus, as an absolute link on this
// server, where to install the GitHub App (details.install_url) or connect
// or reconnect GitHub (details.auth_url). A body that is no error envelope shows as the
// status and the body.
func GitHubAPIError(server string, status int, raw []byte) error {
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				InstallURL string `json:"install_url"`
				AuthURL    string `json:"auth_url"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Error.Message == "" {
		return fmt.Errorf("status %d: %s", status, strings.TrimSpace(string(raw)))
	}
	e := envelope.Error
	msg := e.Message
	if e.Code == "invalid_github_owner" {
		// The API names its JSON field; here it is the flag.
		msg = strings.ReplaceAll(msg, "github_owner", "--github-owner")
	}
	if u := ResolveServerURL(server, e.Details.InstallURL); u != "" {
		msg += "\nInstall the GitHub App: " + u
	}
	if u := ResolveServerURL(server, e.Details.AuthURL); u != "" {
		// The message above says whether to connect or reconnect.
		msg += "\nGitHub: " + u
	}
	return &clierr.Error{Code: clierr.APICode(status, e.Code), Msg: msg}
}

// ResolveServerURL is ref (a path the server answered) as an absolute URL
// on server, or "" when it is empty, malformed, or would leave the server
// (another host or scheme, javascript:, mailto:).
func ResolveServerURL(server, ref string) string {
	if ref == "" {
		return ""
	}
	baseURL, err := url.Parse(server)
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		return ""
	}
	refURL, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	resolvedURL := baseURL.ResolveReference(refURL)
	if (resolvedURL.Scheme != "http" && resolvedURL.Scheme != "https") ||
		resolvedURL.Scheme != baseURL.Scheme || resolvedURL.Host != baseURL.Host {
		return ""
	}
	return resolvedURL.String()
}
