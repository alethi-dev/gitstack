package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repocreate"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

// pruneAction mirrors the server's per-branch prune outcome (githubapp.PruneAction).
type pruneAction struct {
	Branch    string `json:"branch"`
	Merged    bool   `json:"merged"`
	OnGitHub  bool   `json:"on_github"`
	Protected bool   `json:"protected"`
	MergedBy  string `json:"merged_by,omitempty"`
	LandedAt  string `json:"landed_at,omitempty"`
	// PullRequest is set when MergedBy is "pull-request".
	PullRequest int    `json:"pull_request,omitempty"`
	Action      string `json:"action"`
	Error       string `json:"error,omitempty"`
}

// prunePlan is the prune-merged endpoint's response: the plan (apply=false) or
// the outcome (apply=true).
type prunePlan struct {
	DryRun  bool          `json:"dry_run"`
	Actions []pruneAction `json:"actions"`
}

// deletions counts the branches deleted (or that would be deleted, in a plan).
func (p *prunePlan) deletions() int {
	n := 0
	for _, a := range p.Actions {
		if a.Action == "deleted" || a.Action == "deleted-local" {
			n++
		}
	}
	return n
}

// repoPruneAction implements `gs repo prune`: it deletes branches already
// merged into the repo's default branch (squash-merged ones included: the
// server checks content, not just ancestry) from BOTH the GitStack bare repo
// and GitHub in one server-side pass. (`gs cleanup` handles a single branch against
// the GitStack origin only; this is the repo-wide, GitHub-inclusive sweep that
// a `gprune`-style shell helper can't reach because it never touches the
// server's bare repo.)
//
// The default flow is gprune-style: compute the plan, show it, confirm, delete.
// --dry-run stops after the plan; --force skips the confirmation; --keep
// protects branches by glob, on top of the [prune] keep globs in the repo's
// .gitstack/policy.toml. The default branch and branches backing an open
// review are never deleted.
func repoPruneAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs repo prune [<ns>/<name>]")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	keep := c.StringSlice("keep")

	// Always compute the plan first (a server-side dry-run) so the confirmation
	// reflects exactly what will be deleted.
	plan, err := requestRepoPrune(ctx, cfg.Server, cfg.Token, ns, name, keep, false)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(plan)
	}
	renderPrunePlan(os.Stdout, plan)

	n := plan.deletions()
	if n == 0 {
		return nil
	}
	if c.Bool("dry-run") {
		fmt.Printf("\n(dry-run; re-run without --dry-run to delete %d branch(es))\n", n)
		return nil
	}
	if err := confirmPrune(c, ns+"/"+name, n); err != nil {
		return err
	}
	result, err := requestRepoPrune(ctx, cfg.Server, cfg.Token, ns, name, keep, true)
	if err != nil {
		return err
	}
	renderPruneResult(os.Stdout, result)
	return nil
}

// resolveRepoTarget picks the target repo: an explicit <ns>/<name> (or bare
// <name> in the caller's namespace) argument, else the repo inferred from the
// current clone's origin.
func resolveRepoTarget(ctx context.Context, c *cli.Command, cfg *config.Config) (ns, name string, err error) {
	return resolveRepoArg(ctx, cfg, c.Args().First())
}

// resolveRepoArg is resolveRepoTarget for an argument that is not the
// command's first: "" infers the repo from origin.
func resolveRepoArg(ctx context.Context, cfg *config.Config, arg string) (ns, name string, err error) {
	if strings.Count(arg, "/") == 1 {
		// Qualified: no need to ask who the caller is.
		return repocreate.ParseRepoArg(arg, "")
	}
	if arg != "" {
		handle, herr := fetchMyHandle(ctx, cfg)
		if herr != nil {
			return "", "", herr
		}
		return repocreate.ParseRepoArg(arg, handle)
	}
	wd, _ := os.Getwd()
	repo := repoutil.InferRepoFromOrigin(wd)
	if repo == "" {
		return "", "", fmt.Errorf("could not infer repo from origin; pass <ns>/<name>")
	}
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("inferred repo %q is not <ns>/<name>", repo)
	}
	return parts[0], parts[1], nil
}

// confirmPrune gates the destructive apply. --force skips the prompt; a
// non-interactive session without --force refuses rather than block forever.
func confirmPrune(c *cli.Command, repo string, n int) error {
	if c.Bool("force") {
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("refusing to delete %d branch(es) in %s without confirmation; re-run with --force", n, repo)
	}
	fmt.Fprintf(os.Stderr, "Delete %d merged branch(es) in %s on GitStack and GitHub? [y/N]: ", n, repo)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return fmt.Errorf("aborted")
	}
}

// requestRepoPrune POSTs to the prune-merged endpoint and decodes the plan or
// outcome. apply=false computes the plan without deleting anything.
func requestRepoPrune(ctx context.Context, server, token, ns, name string, keep []string, apply bool) (*prunePlan, error) {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/prune-merged"
	if keep == nil {
		keep = []string{}
	}
	body, err := json.Marshal(map[string]any{"keep": keep, "apply": apply})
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
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		// fall through to decode
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusForbidden:
		return nil, fmt.Errorf("you need write access to %s/%s to prune branches", ns, name)
	case http.StatusNotFound:
		return nil, fmt.Errorf("repository %s/%s not found", ns, name)
	case http.StatusBadRequest, http.StatusConflict:
		// 409 is an invalid .gitstack/policy.toml; the message names it.
		return nil, pruneServerErr(res, fmt.Sprintf("cannot prune %s/%s", ns, name))
	default:
		return nil, fmt.Errorf("prune failed: server returned %d", res.StatusCode)
	}
	var plan prunePlan
	if err := json.NewDecoder(res.Body).Decode(&plan); err != nil {
		return nil, fmt.Errorf("decode prune response: %w", err)
	}
	return &plan, nil
}

// pruneServerErr surfaces the server's error message (e.g. "repo is not linked
// to GitHub") when present, falling back to a generic message.
func pruneServerErr(res *http.Response, fallback string) error {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&envelope); err == nil && envelope.Error.Message != "" {
		return fmt.Errorf("%s: %s", fallback, envelope.Error.Message)
	}
	return fmt.Errorf("%s", fallback)
}

func renderPrunePlan(w io.Writer, p *prunePlan) {
	defer renderPruneKept(w, p)
	n := p.deletions()
	if n == 0 {
		fmt.Fprintln(w, "no merged branches to prune")
		return
	}
	fmt.Fprintf(w, "%d merged branch(es) can be deleted:\n", n)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, a := range p.Actions {
		if a.Action != "deleted" && a.Action != "deleted-local" {
			continue
		}
		fmt.Fprintf(tw, "  %s\t%s%s\n", render.SafeLine(a.Branch), pruneWhere(a), pruneHow(a))
	}
	tw.Flush()
}

// renderPruneKept names the branches the server kept for a reason worth
// seeing before confirming: merged branches GitHub holds at a commit it did
// not check, and branches the repo's policy.toml keeps.
func renderPruneKept(w io.Writer, p *prunePlan) {
	renderPruneKeptList(w, p, "kept-github-diverged", "merged branch(es) that GitHub has at another commit")
	renderPruneKeptList(w, p, "kept-policy", "branch(es) listed in .gitstack/policy.toml [prune] keep or [mirror] github_managed")
}

func renderPruneKeptList(w io.Writer, p *prunePlan, action, what string) {
	var kept []string
	for _, a := range p.Actions {
		if a.Action == action {
			kept = append(kept, a.Branch)
		}
	}
	if len(kept) == 0 {
		return
	}
	fmt.Fprintf(w, "kept %d %s:\n", len(kept), what)
	for _, b := range kept {
		fmt.Fprintf(w, "  %s\n", b)
	}
}

func renderPruneResult(w io.Writer, p *prunePlan) {
	deleted, errs := 0, 0
	for _, a := range p.Actions {
		switch a.Action {
		case "deleted", "deleted-local":
			deleted++
		case "error":
			errs++
		}
	}
	fmt.Fprintf(w, "deleted %d branch(es)", deleted)
	if errs > 0 {
		fmt.Fprintf(w, "; %d error(s)", errs)
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, a := range p.Actions {
		switch a.Action {
		case "deleted", "deleted-local":
			fmt.Fprintf(tw, "  %s\t%s%s\n", render.SafeLine(a.Branch), pruneWhere(a), pruneHow(a))
		case "error":
			fmt.Fprintf(tw, "  %s\terror: %s\n", render.SafeLine(a.Branch), render.SafeLine(a.Error))
		}
	}
	tw.Flush()
}

// pruneWhere describes where a branch lived, so the report distinguishes a
// branch removed from GitHub + the bare repo from one that existed locally only.
func pruneWhere(a pruneAction) string {
	if a.OnGitHub {
		return "GitStack + GitHub"
	}
	return "GitStack only"
}

// pruneHow notes a branch found merged by content rather than ancestry (a
// squash merge rewrote its commits) with the default-branch commit its changes
// landed in, so the plan can be checked before confirming. A stale copy of a
// merged PR's branch also names the PR. Ancestor merges need no note.
func pruneHow(a pruneAction) string {
	if a.LandedAt == "" {
		return ""
	}
	sha := a.LandedAt
	if len(sha) > 7 {
		sha = sha[:7]
	}
	switch a.MergedBy {
	case "content":
		return " (squash-merged in " + sha + ")"
	case "pull-request":
		return fmt.Sprintf(" (stale copy of PR #%d, squash-merged in %s)", a.PullRequest, sha)
	}
	return ""
}
