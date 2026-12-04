// Package repoimport calls the server's GitHub import RPC.
package repoimport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

type Options struct {
	GitHubOwner string
	GitHubRepo  string
}

type Result struct {
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	// Warnings are server notes for the user, e.g. GitHub branch protection
	// that will refuse GitStack's pushes.
	Warnings []string `json:"warnings"`
}

func ParseGitHubRepo(input string) (string, string, error) {
	parts := strings.Split(input, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("github repo must be OWNER/REPO")
	}
	return parts[0], parts[1], nil
}

func Run(ctx context.Context, cfg *config.Config, opts Options) (Result, error) {
	body, _ := json.Marshal(map[string]string{
		"github_owner": opts.GitHubOwner,
		"github_repo":  opts.GitHubRepo,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Server+"/api/v1/repos/import/github", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return Result{}, gshttp.WrapConnErr(err, cfg.Server, "POST /repos/import/github")
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return Result{}, repoutil.GitHubAPIError(cfg.Server, res.StatusCode, raw)
	}
	var out Result
	if err := json.Unmarshal(raw, &out); err != nil {
		return Result{}, err
	}
	return out, nil
}
