package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

// gs checks <rev>: a commit's checks, from GET
// /api/v1/repos/{ns}/{name}/commits/{sha}/checks. It needs no review: the
// checks a push(p) asked for on main, a tag or another branch show the
// same way as a review's.

// checksShowFlags are gs checks' own flags.
func checksShowFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
		&cli.BoolFlag{Name: "wait", Usage: "wait until every requested check finishes; exit non-zero if one failed"},
		&cli.DurationFlag{Name: "timeout", Value: 30 * time.Minute, Usage: "with --wait, how long to wait at most"},
	}
}

// commitChecksResponse is the commit checks API's answer: the fields the
// text view and --wait read, and Raw, the body as the server sent it,
// which gs checks --json prints. Printing Raw rather than these fields
// keeps every field the server sends, including ones newer than this gs.
type commitChecksResponse struct {
	SHA          string              `json:"sha"`
	State        string              `json:"state"`
	Required     []commitCheckRow    `json:"required"`
	Optional     []commitCheckRow    `json:"optional"`
	Requested    []requestedCheckRow `json:"requested"`
	PolicyBroken []policyBrokenRow   `json:"policy_broken"`
	Raw          json.RawMessage     `json:"-"`
}

// commitCheckRow is a required or optional check as reported: state is
// passing, failing, running or missing. CarriedFrom is the reviewed tip a
// required check ran on when a squash or rebase land made this commit
// from it: the land's result, not a run on this commit.
type commitCheckRow struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	URL         string `json:"url,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Builder     string `json:"builder,omitempty"`
	CarriedFrom string `json:"carried_from,omitempty"`
}

// requestedCheckRow is one check GitStack asked a builder to run.
type requestedCheckRow struct {
	Name    string `json:"name"`
	Builder string `json:"builder"`
	Request string `json:"request"`
	Target  string `json:"target"`
	Ref     string `json:"ref,omitempty"`
	Review  string `json:"review,omitempty"`
	// State is requested, running, done, error or cancelled; Outcome is a
	// done check's pass, fail or skipped.
	State   string `json:"state"`
	Outcome string `json:"outcome,omitempty"`
	Summary string `json:"summary,omitempty"`
	URL     string `json:"url,omitempty"`
	OnFail  string `json:"on_fail,omitempty"`
}

// finished reports whether the check will report nothing more.
func (c requestedCheckRow) finished() bool {
	return c.State == "done" || c.State == "error" || c.State == "cancelled"
}

// failed reports whether the check failed or could not run.
func (c requestedCheckRow) failed() bool {
	return (c.State == "done" && c.Outcome == "fail") || c.State == "error"
}

// word is the check's state in the web's words.
func (c requestedCheckRow) word() string {
	switch {
	case c.State == "done" && c.Outcome == "pass":
		return "passing"
	case c.State == "done" && c.Outcome == "fail":
		return "failing"
	case c.State == "done":
		return c.Outcome
	}
	return c.State
}

// policyBrokenRow is a ref whose push(p) failed on the commit.
type policyBrokenRow struct {
	Ref       string `json:"ref"`
	SHA       string `json:"sha"`
	Error     string `json:"error"`
	Line      int    `json:"line,omitempty"`
	Source    string `json:"source,omitempty"`
	Path      string `json:"path"`
	PolicySHA string `json:"policy_sha"`
	Review    string `json:"review,omitempty"`
	Current   bool   `json:"current"`
}

func checksShowAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs checks [<rev>] [--wait]")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repoName, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	ns, name, ok := strings.Cut(repoName, "/")
	if !ok {
		return fmt.Errorf("repo %q is not <ns>/<name>", repoName)
	}
	rev := c.Args().First()
	if rev == "" {
		rev = "HEAD"
	}
	var sha, note string
	if c.String("repo") == "" || c.String("repo") == repoutil.InferRepoFromOrigin(wd) {
		sha, note, err = resolveChecksRev(ctx, wd, "origin", rev)
	} else {
		sha, err = resolveCommit(wd, rev)
	}
	if err != nil {
		return err
	}
	if note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	fetch := func(ctx context.Context) (*commitChecksResponse, error) {
		return fetchCommitChecks(ctx, cfg.Server, cfg.Token, ns, name, sha)
	}
	r := newRenderer(c, os.Stdout)
	var res *commitChecksResponse
	var waitErr error
	if c.Bool("wait") {
		if !r.JSON() {
			fmt.Fprintf(os.Stderr, "waiting for the checks on %s %s\n", shortSHA(sha), r.Dim("(Ctrl-C to stop)"))
		}
		res, waitErr = waitCommitChecks(ctx, fetch, c.Duration("timeout"))
		if res == nil {
			return waitErr
		}
	} else if res, err = fetch(ctx); err != nil {
		return err
	}
	if r.JSON() {
		if err := printCommitChecksJSON(r.Out(), res); err != nil {
			return err
		}
	} else {
		printCommitChecks(r, res)
	}
	return waitErr
}

// resolveChecksRev is the commit gs checks shows for rev. A branch name
// means the branch as the server has it, since only pushed commits have
// checks and a local branch (main, most often) can lag the server's: gs
// reads the tip from remote, the way gs stack reads the server's stack.
// note, when set, says which commit that is and where the local ref
// differs. A branch the server lacks, or a server gs cannot reach, falls
// back to the local ref; any other rev resolves locally (resolveCommit).
func resolveChecksRev(ctx context.Context, wd, remote, rev string) (sha, note string, err error) {
	if isFullSHA(rev) || rev == "HEAD" {
		sha, err = resolveCommit(wd, rev)
		return sha, "", err
	}
	localRef := "refs/heads/" + rev
	t := lane.For(ctx, wd, rev)
	if !gitexec.RefExists(ctx, wd, localRef) {
		localRef = t.Tracking(remote)
		if !gitexec.RefExists(ctx, wd, localRef) {
			sha, err = resolveCommit(wd, rev)
			return sha, "", err
		}
	}
	local, err := resolveCommit(wd, localRef)
	if err != nil {
		return "", "", err
	}
	localName := strings.TrimPrefix(strings.TrimPrefix(localRef, "refs/heads/"), "refs/remotes/")
	server, err := remoteTip(ctx, wd, remote, t.TipRef())
	switch {
	case err != nil:
		return local, fmt.Sprintf("could not read %s from %s; showing your %s at %s", render.SafeLine(rev), remote, render.SafeLine(localName), shortSHA(local)), nil
	case server == "" || server == local:
		return local, "", nil
	}
	return server, fmt.Sprintf("showing %s at the server's tip %s; your %s is at %s", render.SafeLine(rev), shortSHA(server), render.SafeLine(localName), shortSHA(local)), nil
}

// remoteTip is ref's commit on remote, "" when remote has no such ref.
func remoteTip(ctx context.Context, wd, remote, ref string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", wd, "ls-remote", remote, ref)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if sha, name, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && name == ref && isFullSHA(sha) {
			return sha, nil
		}
	}
	return "", nil
}

// resolveCommit is rev as a full commit id: a full id as given (so gs
// checks works without a clone), anything else through git in wd.
func resolveCommit(wd, rev string) (string, error) {
	if isFullSHA(rev) {
		return rev, nil
	}
	out, err := exec.Command("git", "-C", wd, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("unknown revision %q", rev)
	}
	return strings.TrimSpace(string(out)), nil
}

func isFullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func fetchCommitChecks(ctx context.Context, server, token, ns, name, sha string) (*commitChecksResponse, error) {
	endpoint := strings.TrimRight(server, "/") + "/api/v1/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/commits/" + sha + "/checks"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, server, "GET commit checks")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("not signed in - run `gs login` first")
	case http.StatusNotFound:
		return nil, fmt.Errorf("%s/%s has no commit %s on the server (push it first?)", ns, name, shortSHA(sha))
	default:
		return nil, fmt.Errorf("gs checks: server returned %d", res.StatusCode)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, server, "GET commit checks")
	}
	var out commitChecksResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("gs checks: the server's answer is not JSON: %w", err)
	}
	out.Raw = body
	return &out, nil
}

// Polling for --wait: how often, and how long a commit with no requested
// checks yet is watched for its first (a push(p) runs moments after the
// push that asks for it).
var (
	commitChecksPoll   = 5 * time.Second
	commitChecksAppear = 60 * time.Second
)

// waitCommitChecks polls fetch until every requested check has finished,
// the commit's push(p) turns out broken, or timeout passes. It answers the
// last read and an error when a check failed, push(p) is broken (nothing
// ran), or it stopped waiting; a nil response only with an error.
func waitCommitChecks(ctx context.Context, fetch func(context.Context) (*commitChecksResponse, error), timeout time.Duration) (*commitChecksResponse, error) {
	start := time.Now()
	for {
		res, err := fetch(ctx)
		if err != nil {
			return nil, err
		}
		if len(res.PolicyBroken) > 0 {
			return res, fmt.Errorf("policy broken on %s: nothing ran", shortSHA(res.SHA))
		}
		running := 0
		var failed []string
		for _, c := range res.Requested {
			switch {
			case !c.finished():
				running++
			case c.failed():
				failed = append(failed, render.SafeLine(c.Name))
			}
		}
		switch {
		case len(res.Requested) == 0 && time.Since(start) >= commitChecksAppear:
			return res, nil
		case len(res.Requested) > 0 && running == 0 && len(failed) > 0:
			return res, fmt.Errorf("checks failed on %s: %s", shortSHA(res.SHA), strings.Join(failed, ", "))
		case len(res.Requested) > 0 && running == 0:
			return res, nil
		case time.Since(start) >= timeout:
			return res, fmt.Errorf("stopped waiting after %s; %d checks still running on %s", timeout, running, shortSHA(res.SHA))
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(commitChecksPoll):
		}
	}
}

// printCommitChecksJSON prints the server's answer as it sent it, one
// line: every field, whether or not this gs knows it.
func printCommitChecksJSON(out io.Writer, res *commitChecksResponse) error {
	_, err := fmt.Fprintln(out, strings.TrimSpace(string(res.Raw)))
	return err
}

// printCommitChecks prints res: each requested check (state, name,
// builder, summary, URL), then the land's checks a squash or rebase land
// carried from the reviewed tip they ran on, then, as information only,
// any reported run no request asked for, then any policy broken ref, in
// bold neutral text.
func printCommitChecks(r *render.Renderer, res *commitChecksResponse) {
	out := r.Out()
	fmt.Fprintf(out, "checks on %s\n", shortSHA(res.SHA))
	seen := map[string]bool{}
	width := 7
	for _, c := range res.Requested {
		width = max(width, len(c.word()))
	}
	for _, c := range res.Required {
		if c.CarriedFrom != "" {
			width = max(width, len(c.State))
		}
	}
	for _, c := range res.Requested {
		seen[c.Name] = true
		word := c.word()
		line := "  " + checkWord(r, word, width) + " " + render.SafeLine(c.Name)
		if c.Builder != "" {
			line += " " + r.Dim("by "+render.SafeLine(c.Builder))
		}
		if c.OnFail != "" {
			line += " " + r.Dim("on_fail="+render.SafeLine(c.OnFail))
		}
		if c.Summary != "" {
			line += "  " + render.SafeLine(c.Summary)
		}
		if c.URL != "" {
			line += "  " + r.Dim(render.SafeLine(c.URL))
		}
		fmt.Fprintln(out, line)
	}
	// The land's checks, which ran on the reviewed tip a squash or rebase
	// land made this commit from, under that tip: never this commit's own
	// runs, and never what --wait reads.
	var tips []string
	for _, c := range res.Required {
		if c.CarriedFrom != "" && !slices.Contains(tips, c.CarriedFrom) {
			tips = append(tips, c.CarriedFrom)
		}
	}
	for _, tip := range tips {
		fmt.Fprintf(out, "land checks on reviewed tip %s\n", shortSHA(render.SafeLine(tip)))
		for _, c := range res.Required {
			if c.CarriedFrom != tip {
				continue
			}
			line := "  " + checkWord(r, c.State, width) + " " + render.SafeLine(c.Name)
			if c.Builder != "" {
				line += " " + r.Dim("by "+render.SafeLine(c.Builder))
			}
			if c.Summary != "" {
				line += "  " + render.SafeLine(c.Summary)
			}
			if c.URL != "" {
				line += "  " + r.Dim(render.SafeLine(c.URL))
			}
			fmt.Fprintln(out, line)
		}
	}
	// Runs no request asked for (a workflow's own trigger, a manual run)
	// show as information only: uncolored, marked, and never what --wait
	// or a revert reads.
	for _, c := range append(append([]commitCheckRow(nil), res.Required...), res.Optional...) {
		if c.CarriedFrom != "" {
			continue
		}
		if seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		line := "  " + r.Dim(c.State+strings.Repeat(" ", max(0, width-len(c.State)))) + " " + render.SafeLine(c.Name) + " " + r.Dim("(not requested)")
		if c.Summary != "" {
			line += "  " + render.SafeLine(c.Summary)
		}
		if c.URL != "" {
			line += "  " + r.Dim(render.SafeLine(c.URL))
		}
		fmt.Fprintln(out, line)
	}
	if len(seen) == 0 && len(tips) == 0 && len(res.PolicyBroken) == 0 {
		fmt.Fprintf(out, "  %s\n", r.Dim("no checks"))
	}
	for _, b := range res.PolicyBroken {
		where := b.Path
		if b.Line > 0 {
			where = fmt.Sprintf("%s:%d", b.Path, b.Line)
		}
		head := r.Bold("policy broken") + " on " + render.SafeLine(strings.TrimPrefix(b.Ref, "refs/heads/"))
		if !b.Current {
			head += " " + r.Dim("(fixed since)")
		}
		fmt.Fprintln(out, head)
		fmt.Fprintf(out, "  %s\n", render.SafeLine(b.Error))
		if b.Source != "" {
			fmt.Fprintf(out, "  %s %s\n", r.Dim(where), render.SafeLine(strings.TrimSpace(b.Source)))
		}
		if b.Review != "" {
			fmt.Fprintf(out, "  %s %s\n", r.Dim("landed in"), r.ID(render.SafeLine(b.Review)))
		}
		fmt.Fprintf(out, "  %s\n", r.Dim("nothing ran on this commit and nothing reverts"))
	}
}

// checkWord is a check's state word padded to width: passing green,
// failing and error red, the rest plain.
func checkWord(r *render.Renderer, word string, width int) string {
	pad := strings.Repeat(" ", max(0, width-len(word)))
	switch word {
	case "passing":
		return r.OK(word) + pad
	case "failing", "error", "errored":
		return r.Bad(word) + pad
	}
	return word + pad
}
