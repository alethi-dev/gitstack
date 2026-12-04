package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// repoResyncGitHubAction makes the repo's GitHub mirror match GitStack where
// it is safe to: branches GitHub lacks, and branches GitHub still has at the
// tip gs last pushed there (a mirror that fell behind, e.g. after a rejected
// push or a GitHub outage). A branch moved on GitHub directly (a rollback, a
// commit pushed there) is left alone and listed, unless named with --force.
// The server pushes in the background and returns immediately, so this
// reports "started", not "finished".
func repoResyncGitHubAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs repo resync-github [--force <branch>]... [<ns>/<name>]")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	res, err := requestMirrorResync(ctx, cfg.Server, cfg.Token, ns, name, c.StringSlice("force"))
	if err != nil {
		return err
	}
	printResyncResult(newRenderer(c, os.Stdout), ns, name, res)
	return nil
}

// resyncResponse is the 202 body of POST .../mirror/retry.
type resyncResponse struct {
	Pushing []string     `json:"pushing"`
	Skipped []resyncSkip `json:"skipped"`
	// Managed are GitHub-managed branches, which a resync never pushes.
	Managed []string `json:"managed"`
	// PushingTags are the tags GitHub lacks, which the resync creates;
	// SkippedTags are the ones GitHub has at another object.
	PushingTags []string        `json:"pushing_tags"`
	SkippedTags []resyncTagSkip `json:"skipped_tags"`
}

type resyncTagSkip struct {
	Tag       string `json:"tag"`
	GitHubSHA string `json:"github_sha"`
	ForgeSHA  string `json:"forge_sha"`
}

type resyncSkip struct {
	Branch    string `json:"branch"`
	GitHubSHA string `json:"github_sha"`
	ForgeSHA  string `json:"forge_sha"`
}

func printResyncResult(r *render.Renderer, ns, name string, res *resyncResponse) {
	fmt.Fprintf(r.Out(), "resync started for %s/%s - branches are pushing to GitHub in the background\n", ns, name)
	if len(res.Managed) > 0 {
		fmt.Fprintf(r.Out(), "left to GitHub (managed on GitHub): %s\n", safeLineJoin(res.Managed, ", "))
	}
	if len(res.Skipped) > 0 {
		fmt.Fprintf(r.Out(), "left alone (changed on GitHub outside GitStack):\n")
		flags := ""
		for _, sk := range res.Skipped {
			github := "GitHub has " + shortSHA(sk.GitHubSHA)
			gitstack := "gone from GitStack"
			if sk.ForgeSHA != "" {
				gitstack = "GitStack has " + shortSHA(sk.ForgeSHA)
			}
			fmt.Fprintf(r.Out(), "  %s %s, %s\n", r.Warn(render.SafeLine(sk.Branch)), github, gitstack)
			flags += " --force " + shellQuoteRef(sk.Branch)
		}
		fmt.Fprintf(r.Out(), "%s\n", r.Dim(render.SafeLine("to keep GitHub's version:   gs repo pull-github"+flags)))
		fmt.Fprintf(r.Out(), "%s\n", r.Dim(render.SafeLine("to keep GitStack's version: gs repo resync-github"+flags)))
	}
	if len(res.PushingTags) > 0 {
		fmt.Fprintf(r.Out(), "creating tags GitHub lacks: %s\n", safeLineJoin(res.PushingTags, ", "))
	}
	if len(res.SkippedTags) > 0 {
		fmt.Fprintf(r.Out(), "tags left alone (GitHub has another object under the name):\n")
		for _, sk := range res.SkippedTags {
			fmt.Fprintf(r.Out(), "  %s GitHub has %s, GitStack has %s\n", r.Warn(render.SafeLine(sk.Tag)), shortSHA(sk.GitHubSHA), shortSHA(sk.ForgeSHA))
		}
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("tags never move: a repo owner deletes the tag on GitHub or here (gs tag -d <name>) to settle it"))
	}
	fmt.Fprintf(r.Out(), "next: gs repo mirror-status %s/%s   (per-branch outcomes as they complete)\n", ns, name)
}

// safeLineJoin joins server-sent names for one line of output, each one
// through render.SafeLine.
func safeLineJoin(xs []string, sep string) string {
	safe := make([]string, len(xs))
	for i, x := range xs {
		safe[i] = render.SafeLine(x)
	}
	return strings.Join(safe, sep)
}

// requestMirrorResync asks the server to resync the GitHub mirror. The
// server plans which branches are safe to push, starts the pushes in the
// background, and responds 202 with the branches it left alone.
func requestMirrorResync(ctx context.Context, server, token, ns, name string, force []string) (*resyncResponse, error) {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/mirror/retry"
	if force == nil {
		force = []string{}
	}
	body, err := json.Marshal(map[string]any{"force": force})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, server, "POST mirror/retry")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		var out resyncResponse
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return &out, nil
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		return nil, fmt.Errorf("you need write access to %s/%s to resync it", ns, name)
	case http.StatusNotFound:
		return nil, fmt.Errorf("repository %s/%s not found", ns, name)
	case http.StatusBadRequest:
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.NewDecoder(res.Body).Decode(&e) == nil && e.Error.Code == "github_managed" {
			return nil, errors.New(e.Error.Message)
		}
		return nil, fmt.Errorf("%s/%s has no GitHub mirror configured", ns, name)
	case http.StatusBadGateway:
		// Key on the server's error code: a gateway (Railway, during a
		// rolling deploy) also answers 502, with no such body.
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&e)
		switch e.Error.Code {
		case "github_unreadable":
			return nil, fmt.Errorf("could not read the branches on GitHub, so nothing was pushed; try again shortly")
		case "github_credentials":
			return nil, errors.New(e.Error.Message)
		}
		return nil, fmt.Errorf("resync failed: server returned 502 (it may be restarting); try again shortly")
	case http.StatusServiceUnavailable:
		return nil, fmt.Errorf("the GitHub App integration is not enabled on this server")
	default:
		return nil, fmt.Errorf("resync failed: server returned %d", res.StatusCode)
	}
}
