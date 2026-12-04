// Package repocreate calls the server's POST /api/v1/repos RPC.
package repocreate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

// ParseRepoArg accepts "ns/name" or "name" and returns (ns, name, err).
// When the input contains no "/", defaultNS is used as the namespace.
func ParseRepoArg(input, defaultNS string) (string, string, error) {
	if input == "" {
		return "", "", errors.New("repo argument required")
	}
	parts := strings.Split(input, "/")
	switch len(parts) {
	case 1:
		if defaultNS == "" {
			return "", "", errors.New("no namespace and no default namespace available")
		}
		return defaultNS, parts[0], nil
	case 2:
		if parts[0] == "" || parts[1] == "" {
			return "", "", fmt.Errorf("invalid repo %q", input)
		}
		return parts[0], parts[1], nil
	default:
		return "", "", fmt.Errorf("invalid repo %q (too many segments)", input)
	}
}

type Options struct {
	Namespace string
	Name      string
	Seed      bool
	// Visibility is "public" or "private"; "" leaves it to the server,
	// which makes the repo private.
	Visibility string
	// FirstReview numbers the repo's first review (R<FirstReview>); 0
	// leaves it at R1.
	FirstReview int
}

// Run posts to /api/v1/repos and returns the clone URL.
func Run(ctx context.Context, cfg *config.Config, ns, name string) (string, error) {
	return RunWithOptions(ctx, cfg, Options{Namespace: ns, Name: name})
}

// RunWithOptions posts to /api/v1/repos and returns the clone URL.
func RunWithOptions(ctx context.Context, cfg *config.Config, opts Options) (string, error) {
	payload := map[string]any{
		"namespace":  opts.Namespace,
		"name":       opts.Name,
		"seed":       opts.Seed,
		"visibility": opts.Visibility,
	}
	if opts.FirstReview != 0 {
		payload["first_review"] = opts.FirstReview
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", cfg.Server+"/api/v1/repos", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return "", gshttp.WrapConnErr(err, cfg.Server, "POST /repos")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		return "", createError(cfg.Server, opts, res.StatusCode, b)
	}
	var out struct {
		CloneURL string `json:"clone_url"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.CloneURL, nil
}

type GitHubBackedOptions struct {
	Namespace   string
	Name        string
	GitHubOwner string
	Visibility  string
	// FirstReview numbers the repo's first review (R<FirstReview>); 0
	// starts at R1.
	FirstReview int
}

// GitHubBackedResult is a GitHub-backed create's outcome: where to clone
// from, and anything the server warns about (e.g. GitHub branch protection
// that will refuse GitStack's pushes).
type GitHubBackedResult struct {
	CloneURL string   `json:"clone_url"`
	Warnings []string `json:"warnings"`
}

// RunGitHubBacked creates a GitStack repo plus a linked GitHub repository.
func RunGitHubBacked(ctx context.Context, cfg *config.Config, opts GitHubBackedOptions) (GitHubBackedResult, error) {
	payload := map[string]any{
		"namespace":    opts.Namespace,
		"name":         opts.Name,
		"github_owner": opts.GitHubOwner,
		"visibility":   opts.Visibility,
	}
	if opts.FirstReview != 0 {
		payload["first_review"] = opts.FirstReview
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", cfg.Server+"/api/v1/repos/create/github", bytes.NewReader(body))
	if err != nil {
		return GitHubBackedResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return GitHubBackedResult{}, gshttp.WrapConnErr(err, cfg.Server, "POST /repos/create/github")
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		return GitHubBackedResult{}, repoutil.GitHubAPIError(cfg.Server, res.StatusCode, raw)
	}
	var out GitHubBackedResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return GitHubBackedResult{}, err
	}
	return out, nil
}

// createError is a refused create as gs shows it: the server's message
// (repoutil.GitHubAPIError reads the envelope), and, when the namespace's
// trial of private repos ended, the command that creates the repo public.
func createError(server string, opts Options, status int, raw []byte) error {
	err := repoutil.GitHubAPIError(server, status, raw)
	var envelope struct {
		Error struct {
			Details struct {
				Feature string `json:"feature"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Error.Details.Feature != "private_trial" {
		return err
	}
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		return err
	}
	ce.Msg += "\nnext: gs repo create " + opts.Namespace + "/" + opts.Name + " --visibility public"
	return ce
}
