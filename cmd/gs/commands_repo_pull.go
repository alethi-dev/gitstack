package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// repoPullGitHubAction implements `gs repo pull-github`: bring GitHub's
// branches into GitStack (POST /repos/{ns}/{name}/pull). It only moves
// GitStack branches forward to GitHub's tip, creates branches only GitHub
// has, and never pushes to GitHub. A branch the two sides disagree on (a
// rollback or a commit made on GitHub) is skipped unless named with
// --force, which sets GitStack's branch to GitHub's version. It is the
// "keep GitHub's version" counterpart to `gs repo resync-github --force`.
// The default branch never takes GitHub commits that change an
// owner-controlled .gitstack file unless a repo owner passes
// --accept-owner-files. --tags also creates every tag GitHub has and
// GitStack lacks; a tag the two sides have at different objects is
// reported and left as GitStack has it, since tags never move.
func repoPullGitHubAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs repo pull-github [--force <branch>]... [--accept-owner-files] [--tags] [--dry-run] [<ns>/<name>]")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	rep, err := requestRepoPull(ctx, cfg.Server, cfg.Token, ns, name, pullRequestOptions{
		Force: c.StringSlice("force"), DryRun: c.Bool("dry-run"), AcceptOwnerFiles: c.Bool("accept-owner-files"), Tags: c.Bool("tags"),
	})
	if err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	printPullReport(r, ns, name, rep)
	if c.Bool("tags") {
		printPullTags(r, rep)
	}
	return nil
}

// pullReport is the pull endpoint's response (adminstate.RepoPullReport).
type pullReport struct {
	DryRun bool `json:"dry_run"`
	// DefaultBranch is never forced, so no hint offers --force for it.
	DefaultBranch string `json:"default_branch"`
	Actions       []struct {
		Branch string `json:"branch"`
		Local  string `json:"local"`
		GitHub string `json:"github"`
		Action string `json:"action"`
	} `json:"actions"`
	// Tags is the per-tag result of a --tags pull.
	Tags []struct {
		Tag    string `json:"tag"`
		Local  string `json:"local"`
		GitHub string `json:"github"`
		Action string `json:"action"`
	} `json:"tags"`
}

// printPullTags prints a --tags pull's tags: each one created and each
// conflict by name, the rest as counts, since a repo can have hundreds.
func printPullTags(r *render.Renderer, rep *pullReport) {
	fmt.Fprintf(r.Out(), "tags:\n")
	if len(rep.Tags) == 0 {
		fmt.Fprintf(r.Out(), "  %s\n", r.Dim("no tags on either side"))
		return
	}
	inSync, localOnly, conflicts := 0, 0, 0
	for _, a := range rep.Tags {
		switch a.Action {
		case "created":
			fmt.Fprintf(r.Out(), "  %s %s at %s\n", render.SafeLine(a.Tag), r.OK("created"), shortSHA(a.GitHub))
		case "conflict":
			conflicts++
			fmt.Fprintf(r.Out(), "  %s %s (GitHub has %s, GitStack keeps %s)\n", render.SafeLine(a.Tag), r.Warn("conflict"), shortSHA(a.GitHub), shortSHA(a.Local))
		case "up-to-date":
			inSync++
		case "local-only":
			localOnly++
		default:
			fmt.Fprintf(r.Out(), "  %s %s\n", render.SafeLine(a.Tag), render.SafeLine(a.Action))
		}
	}
	if inSync > 0 || localOnly > 0 {
		fmt.Fprintf(r.Out(), "  %s\n", r.Dim(fmt.Sprintf("%d already in sync, %d only in GitStack", inSync, localOnly)))
	}
	if conflicts > 0 {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("tags never move: to take GitHub's version of a tag in conflict, a repo owner deletes it in GitStack and runs this again; to keep GitStack's, delete it on GitHub"))
	}
}

func printPullReport(r *render.Renderer, ns, name string, rep *pullReport) {
	verb := "pulled"
	if rep.DryRun {
		verb = "dry run, nothing changed:"
	}
	fmt.Fprintf(r.Out(), "github.com → %s/%s %s\n", ns, name, verb)
	if len(rep.Actions) == 0 {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("no branches"))
		return
	}
	var diverged, ahead []string
	held := false
	for _, a := range rep.Actions {
		gh, local := shortSHA(a.GitHub), shortSHA(a.Local)
		var line string
		switch a.Action {
		case "up-to-date":
			line = r.OK("up to date") + " " + r.Dim(gh)
		case "pull-ff":
			line = r.OK("fast-forwarded") + " " + local + " -> " + gh
		case "created":
			line = r.OK("created") + " at " + gh
		case "forced":
			line = r.Warn("overwritten with GitHub's version") + " " + local + " -> " + gh
		case "skipped-divergent":
			if a.Branch != rep.DefaultBranch {
				diverged = append(diverged, a.Branch)
			}
			line = r.Warn("skipped: GitHub and GitStack differ") + " (GitHub has " + gh + ", GitStack has " + local + ")"
		case "local-ahead":
			if a.Branch != rep.DefaultBranch {
				ahead = append(ahead, a.Branch)
			}
			line = r.Dim("skipped: GitStack is ahead") + " (GitHub has " + gh + ", GitStack has " + local + ")"
		case "local-only":
			line = r.Dim("only in GitStack")
		case "kept-default":
			line = r.Warn("skipped: the default branch is never overwritten") + " (GitHub has " + gh + ", GitStack has " + local + "); to undo a change there, land a revert"
		case "held-owner-files":
			held = true
			line = r.Warn("held: GitHub's commits change .gitstack/policy.toml or checks.toml, which need a repo owner") + " (GitHub has " + gh + ", GitStack has " + local + ")"
		case "kept-open-reviews":
			line = r.Warn("skipped: it has open reviews, which sit on GitStack's version") + " (GitHub has " + gh + "); land or abandon them first"
		default:
			line = render.SafeLine(a.Action)
		}
		fmt.Fprintf(r.Out(), "  %s %s\n", render.SafeLine(a.Branch), line)
	}
	if len(diverged) > 0 {
		flags := ""
		for _, b := range diverged {
			flags += " --force " + shellQuoteRef(b)
		}
		fmt.Fprintf(r.Out(), "%s\n", r.Dim(render.SafeLine("to keep GitHub's version: gs repo pull-github"+flags)))
		fmt.Fprintf(r.Out(), "%s\n", r.Dim(render.SafeLine("to keep GitStack's version: gs repo resync-github"+flags)))
	}
	if held {
		fmt.Fprintf(r.Out(), "%s\n", r.Dim("after checking the change on GitHub, a repo owner takes it with: gs repo pull-github --accept-owner-files"))
	}
	if len(ahead) > 0 {
		flags := ""
		for _, b := range ahead {
			flags += " --force " + shellQuoteRef(b)
		}
		fmt.Fprintf(r.Out(), "%s\n", r.Dim(render.SafeLine("if GitHub was moved back on purpose (a rollback), keep it: gs repo pull-github"+flags)))
	}
}

// pullRequestOptions are the pull endpoint's request fields.
type pullRequestOptions struct {
	Force            []string
	DryRun           bool
	AcceptOwnerFiles bool
	Tags             bool
}

func requestRepoPull(ctx context.Context, server, token, ns, name string, opts pullRequestOptions) (*pullReport, error) {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/pull"
	force := opts.Force
	if force == nil {
		force = []string{}
	}
	payload := map[string]any{"force": force, "dry_run": opts.DryRun}
	if opts.AcceptOwnerFiles {
		payload["accept_owner_files"] = true
	}
	if opts.Tags {
		payload["tags"] = true
	}
	body, err := json.Marshal(payload)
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
		return nil, gshttp.WrapConnErr(err, server, "POST pull")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		if opts.AcceptOwnerFiles {
			return nil, fmt.Errorf("only an owner of %s/%s (or a site admin) can accept changes to its .gitstack owner files", ns, name)
		}
		return nil, fmt.Errorf("only an owner of %s/%s (or a site admin) can pull from GitHub", ns, name)
	case http.StatusNotFound:
		return nil, fmt.Errorf("repository %s/%s not found", ns, name)
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusServiceUnavailable:
		return nil, pruneServerErr(res, fmt.Sprintf("cannot pull %s/%s from GitHub", ns, name))
	default:
		return nil, fmt.Errorf("pull failed: server returned %d", res.StatusCode)
	}
	var rep pullReport
	if err := json.NewDecoder(res.Body).Decode(&rep); err != nil {
		return nil, fmt.Errorf("decode pull response: %w", err)
	}
	return &rep, nil
}
