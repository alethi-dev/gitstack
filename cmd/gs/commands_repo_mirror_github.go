package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

// repoMirrorGitHubAction mirrors an existing repo to a new GitHub
// repository (POST /repos/{ns}/{name}/mirror/github): the server creates
// it, links it and starts pushing every branch. gs then follows the pushes
// through mirror-status for a while and prints how each branch went.
func repoMirrorGitHubAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs repo mirror-github [--owner <owner>] [--name <name>] [--visibility private|public] [<ns>/<name>]")
	}
	visibility := c.String("visibility")
	if visibility != "" && visibility != "private" && visibility != "public" {
		return fmt.Errorf("--visibility must be private or public")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	res, err := requestMirrorGitHub(ctx, cfg.Server, cfg.Token, ns, name, mirrorGitHubRequest{
		GitHubOwner: c.String("owner"), Name: c.String("name"), Visibility: visibility,
	})
	if err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	var branches []mirrorBranchOutcome
	if !res.PendingInstall && len(res.Pushing) > 0 {
		branches = waitForMirrorPushes(ctx, cfg.Server, cfg.Token, ns, name, res.Pushing, mirrorGitHubWait)
	}
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(mirrorGitHubJSON{
			GitHubURL: res.GitHubURL, PendingInstall: res.PendingInstall,
			InstallURL: repoutil.ResolveServerURL(cfg.Server, res.InstallURL),
			Branches:   branches, Managed: res.Managed, Warnings: res.Warnings,
		})
	}
	printMirrorGitHub(r, cfg.Server, ns, name, visibility, res, branches)
	return nil
}

// mirrorGitHubWait is how long gs follows the first pushes before it
// leaves the rest to gs repo mirror-status.
var mirrorGitHubWait = 60 * time.Second

type mirrorGitHubRequest struct {
	GitHubOwner string `json:"github_owner,omitempty"`
	Name        string `json:"name,omitempty"`
	Visibility  string `json:"visibility,omitempty"`
}

type mirrorGitHubResponse struct {
	GitHubURL      string   `json:"github_url"`
	PendingInstall bool     `json:"pending_install"`
	InstallURL     string   `json:"install_url"`
	Pushing        []string `json:"pushing"`
	Managed        []string `json:"managed"`
	Warnings       []string `json:"warnings"`
}

// mirrorBranchOutcome is one branch's first push: State is "ok",
// "failing" or "pushing" (still going when gs stopped waiting).
type mirrorBranchOutcome struct {
	Branch string `json:"branch"`
	State  string `json:"state"`
	SHA    string `json:"sha,omitempty"`
	Error  string `json:"error,omitempty"`
}

type mirrorGitHubJSON struct {
	GitHubURL      string                `json:"github_url"`
	PendingInstall bool                  `json:"pending_install"`
	InstallURL     string                `json:"install_url,omitempty"`
	Branches       []mirrorBranchOutcome `json:"branches"`
	Managed        []string              `json:"managed"`
	Warnings       []string              `json:"warnings,omitempty"`
}

func requestMirrorGitHub(ctx context.Context, server, token, ns, name string, body mirrorGitHubRequest) (*mirrorGitHubResponse, error) {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/mirror/github"
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, server, "POST mirror/github")
	}
	defer res.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	switch res.StatusCode {
	case http.StatusOK:
		var out mirrorGitHubResponse
		if err := json.Unmarshal(payload, &out); err != nil {
			return nil, err
		}
		return &out, nil
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(payload, &e) == nil && e.Error.Code == "forbidden" {
			return nil, fmt.Errorf("only an owner of %s/%s can mirror it to GitHub", ns, name)
		}
	case http.StatusNotFound:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(payload, &e) == nil && e.Error.Code != "" {
			return nil, fmt.Errorf("repository %s/%s not found", ns, name)
		}
		// The route is missing: a server from before mirror-github.
		return nil, fmt.Errorf("this server cannot mirror an existing repository yet; gs repo mirror-github needs a newer server")
	}
	return nil, repoutil.GitHubAPIError(server, res.StatusCode, payload)
}

// waitForMirrorPushes polls mirror-status until every branch in pushing has
// an outcome, or wait runs out.
func waitForMirrorPushes(ctx context.Context, server, token, ns, name string, pushing []string, wait time.Duration) []mirrorBranchOutcome {
	out := make([]mirrorBranchOutcome, len(pushing))
	for i, b := range pushing {
		out[i] = mirrorBranchOutcome{Branch: b, State: "pushing"}
	}
	deadline := time.Now().Add(wait)
	for {
		if st, err := fetchMirrorStatus(ctx, server, token, ns, name); err == nil {
			rows := map[string]mirrorRefStatus{}
			for _, row := range st.Refs {
				rows[strings.TrimPrefix(row.Ref, "refs/heads/")] = row
			}
			done := true
			for i := range out {
				row, ok := rows[out[i].Branch]
				switch {
				case ok && row.Error != "":
					out[i].State, out[i].Error, out[i].SHA = "failing", row.Error, ""
				case ok && row.SHA != "" && row.SHA == row.ForgeSHA:
					out[i].State, out[i].SHA, out[i].Error = "ok", row.SHA, ""
				default:
					out[i].State = "pushing"
					done = false
				}
			}
			if done {
				return out
			}
		}
		if !time.Now().Before(deadline) {
			return out
		}
		select {
		case <-ctx.Done():
			return out
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func printMirrorGitHub(r *render.Renderer, server, ns, name, visibility string, res *mirrorGitHubResponse, branches []mirrorBranchOutcome) {
	if visibility == "" {
		visibility = "private"
	}
	ghURL := render.SafeLine(res.GitHubURL)
	ghRepo := strings.TrimPrefix(ghURL, "https://")
	fmt.Fprintf(r.Out(), "created %s (%s) and linked it to %s/%s\n", ghRepo, visibility, ns, name)
	fmt.Fprintf(r.Out(), "%s\n", ghURL)
	for _, w := range res.Warnings {
		fmt.Fprintf(r.Out(), "%s\n", r.Warn("warning: "+render.SafeLine(w)))
	}
	if res.PendingInstall {
		fmt.Fprintf(r.Out(), "%s\n", r.Warn("the GitStack app cannot reach the new repository yet, so nothing was pushed"))
		if u := repoutil.ResolveServerURL(server, res.InstallURL); u != "" {
			fmt.Fprintf(r.Out(), "give the app access to it on GitHub: %s\n", u)
		}
		fmt.Fprintf(r.Out(), "next: gs repo mirror-github %s/%s   (finishes the mirror once the app has access)\n", ns, name)
		return
	}
	if len(res.Managed) > 0 {
		fmt.Fprintf(r.Out(), "left to GitHub (managed on GitHub): %s\n", safeLineJoin(res.Managed, ", "))
	}
	if len(branches) == 0 {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("no branches to push"))
		return
	}
	// Escape before measuring, so the padding counts the text printed.
	names := make([]string, len(branches))
	width := 0
	for i, b := range branches {
		names[i] = render.SafeLine(b.Branch)
		width = max(width, len(names[i]))
	}
	pending := false
	for i, b := range branches {
		label := fmt.Sprintf("  %-*s  ", width, names[i])
		switch b.State {
		case "ok":
			fmt.Fprintf(r.Out(), "%s%s %s\n", label, r.OK("pushed"), shortSHA(b.SHA))
		case "failing":
			fmt.Fprintf(r.Out(), "%s%s %s\n", label, r.Warn("failed:"), render.SafeLine(b.Error))
		default:
			pending = true
			fmt.Fprintf(r.Out(), "%s%s\n", label, r.Dim("still pushing"))
		}
	}
	if pending {
		fmt.Fprintf(r.Out(), "next: gs repo mirror-status %s/%s   (per-branch outcomes as they complete)\n", ns, name)
	}
}
