package review

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// runComment posts a new comment on a review and prints the new
// comment_id to stdout in the form `comment <id> on <review>`. The thread
// id (= the new comment_id for top-level comments) is parsable from the
// first line, so callers can capture it for follow-up reply/resolve.
//
// Anchor selection from opts:
//   - AnchorFile empty               → review-level   {kind:"review"}
//   - AnchorFile set, AnchorLine ""  → file-level     {kind:"file", commit_sha, file}
//   - AnchorFile and AnchorLine "N"  → line-level     {kind:"line", commit_sha, file, start_line=end_line=N}
//   - AnchorFile and AnchorLine "N:M", M>N → range    {kind:"range", commit_sha, file, start_line=N, end_line=M}
//   - AnchorSide "old" on a line or range adds side:"old": the lines are
//     lines of the diff's base, which is how a removed line is named
//
// AnchorCommit defaults to HEAD when AnchorFile is set and AnchorCommit
// isn't explicit. An old-side anchor without AnchorCommit names the base
// `gs review diff` draws the patchset's diff against (the patchset's
// recorded base, or the merge-base with the base branch at the bottom of the
// stack).
func runComment(ctx context.Context, c *client, opts Options) error {
	anchor, err := buildCommentAnchor(ctx, c, opts)
	if err != nil {
		return err
	}
	// Mint the comment_id client-side and send it through; the server
	// accepts a client-supplied comment_id and reflects it in the aggregate
	// response, so the CLI can print it without parsing the response shape.
	cmtID, err := ulid.New()
	if err != nil {
		return fmt.Errorf("generate comment_id: %w", err)
	}
	body := map[string]any{
		"ops": []map[string]any{
			{"op": "comment_created", "comment_id": cmtID, "body": opts.Message, "anchor": anchor},
		},
	}
	if opts.Patchset > 0 {
		body["view_patchset"] = opts.Patchset
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/submit", body, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "comment %s on %s\n", cmtID, opts.ReviewID)
	return nil
}

// buildCommentAnchor constructs the anchor map from opts. Returns an error
// for bad inputs (--line without --file, malformed line spec, rev-parse of
// AnchorCommit fails).
func buildCommentAnchor(ctx context.Context, c *client, opts Options) (map[string]any, error) {
	if opts.AnchorFile == "" {
		if opts.AnchorLine != "" {
			return nil, fmt.Errorf("--line requires --file")
		}
		return map[string]any{"kind": "review"}, nil
	}

	old := false
	switch opts.AnchorSide {
	case "", "new":
	case "old":
		if opts.AnchorLine == "" {
			return nil, fmt.Errorf("--side old needs --line: only a line of the diff has an old side")
		}
		old = true
	default:
		return nil, fmt.Errorf("--side %q: want new or old", opts.AnchorSide)
	}

	commit := opts.AnchorCommit
	switch {
	case commit == "" && old:
		agg, err := fetchAggregate(ctx, c, opts)
		if err != nil {
			return nil, fmt.Errorf("--side old: %w", err)
		}
		ps, err := selectPatchset(agg, opts.Patchset)
		if err != nil {
			return nil, fmt.Errorf("--side old: %w", err)
		}
		wd, err := workdir(opts)
		if err != nil {
			return nil, fmt.Errorf("--side old: %w", err)
		}
		commit, err = resolveDiffBase(ctx, wd, agg, ps)
		if err != nil {
			return nil, fmt.Errorf("--side old: %w", err)
		}
	case commit == "":
		out, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
		if err != nil {
			return nil, fmt.Errorf("rev-parse HEAD for anchor: %w", err)
		}
		commit = strings.TrimSpace(string(out))
	default:
		// Resolve user-provided commit-ish to a full SHA.
		out, err := exec.CommandContext(ctx, "git", "rev-parse", "--verify", commit+"^{commit}").Output()
		if err != nil {
			return nil, fmt.Errorf("rev-parse %q: %w", commit, err)
		}
		commit = strings.TrimSpace(string(out))
	}

	if opts.AnchorLine == "" {
		return map[string]any{
			"kind":       "file",
			"commit_sha": commit,
			"file":       opts.AnchorFile,
		}, nil
	}

	start, end, err := parseLineSpec(opts.AnchorLine)
	if err != nil {
		return nil, err
	}
	anchor := map[string]any{
		"kind":       lineAnchorKind(start, end),
		"file":       opts.AnchorFile,
		"start_line": start,
		"end_line":   end,
		"commit_sha": commit,
	}
	if old {
		anchor["side"] = "old"
	}
	return anchor, nil
}

// lineAnchorKind picks the server anchor kind for a parsed line spec. The
// server's line kind requires start_line == end_line and its range kind
// requires end_line > start_line, so a single line ("N" or "N:N") is a line
// anchor and any wider span is a range anchor.
func lineAnchorKind(start, end int) string {
	if end > start {
		return "range"
	}
	return "line"
}

// parseLineSpec accepts "N" (single line) or "N:M" (range). Both bounds
// must be positive integers; M must be >= N for ranges.
func parseLineSpec(s string) (start, end int, err error) {
	if s == "" {
		return 0, 0, fmt.Errorf("--line: empty")
	}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		start, err = strconv.Atoi(s[:i])
		if err != nil {
			return 0, 0, fmt.Errorf("--line %q: start: %v", s, err)
		}
		end, err = strconv.Atoi(s[i+1:])
		if err != nil {
			return 0, 0, fmt.Errorf("--line %q: end: %v", s, err)
		}
		if start <= 0 || end <= 0 {
			return 0, 0, fmt.Errorf("--line %q: want positive N:M", s)
		}
		if end < start {
			return 0, 0, fmt.Errorf("--line %q: end line %d is before start line %d; write the range low to high (%d:%d)", s, end, start, end, start)
		}
		return start, end, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, 0, fmt.Errorf("--line %q: %v", s, err)
	}
	if n <= 0 {
		return 0, 0, fmt.Errorf("--line %q: want positive integer", s)
	}
	return n, n, nil
}

func runLGTM(ctx context.Context, c *client, opts Options) error {
	if opts.Stack {
		return runLGTMStack(ctx, c, opts)
	}
	body := map[string]any{"verdict": "lgtm"}
	if opts.Patchset > 0 {
		body["view_patchset"] = opts.Patchset
	}
	var out struct {
		LGTM *struct {
			Counts bool   `json:"counts"`
			Reason string `json:"reason"`
		} `json:"lgtm"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/submit", body, &out); err != nil {
		return err
	}
	note := ""
	if out.LGTM != nil && !out.LGTM.Counts {
		note = " (" + uncountedLGTM(out.LGTM.Reason) + ")"
	}
	fmt.Fprintf(opts.Stdout, "approved %s%s\n", opts.ReviewID, note)
	return nil
}

// uncountedLGTM says that an LGTM the server recorded does not count
// toward landing, and why. Anyone who can read a public repo may LGTM;
// only a writer's or owner's LGTM counts, and none on a pull request
// whose pusher the server can't tell.
func uncountedLGTM(reason string) string {
	const msg = "doesn't count toward landing"
	switch reason {
	case "no_write":
		return msg + ": you have read access"
	case "unknown_pusher":
		return msg + ": no one can tell who pushed this pull request"
	}
	return msg
}

// runLGTMStack approves every review of opts.ReviewID's stack the caller
// may approve (the server picks them: open, not the caller's own, not
// already approved), each at its latest patchset. The server approves what
// it can and lists the rest, so a partial result prints both and fails.
func runLGTMStack(ctx context.Context, c *client, opts Options) error {
	if opts.Patchset > 0 {
		return fmt.Errorf("--patchset can't be combined with --stack: each review is approved at its latest patchset")
	}
	var out struct {
		LGTMStack struct {
			Given  []string `json:"given"`
			Failed []struct {
				ReviewID string `json:"review_id"`
				Message  string `json:"message"`
			} `json:"failed"`
		} `json:"lgtm_stack"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/lgtm_stack", map[string]any{}, &out); err != nil {
		return err
	}
	res := out.LGTMStack
	if len(res.Given) > 0 {
		given := make([]string, len(res.Given))
		for i, id := range res.Given {
			given[i] = render.SafeLine(id)
		}
		fmt.Fprintf(opts.Stdout, "approved %s\n", strings.Join(given, " "))
	}
	if len(res.Failed) == 0 {
		return nil
	}
	lines := make([]string, len(res.Failed))
	for i, f := range res.Failed {
		lines[i] = fmt.Sprintf("  %s: %s", f.ReviewID, f.Message)
	}
	return fmt.Errorf("could not approve %d of the stack's reviews:\n%s", len(res.Failed), strings.Join(lines, "\n"))
}

func runNoLGTM(ctx context.Context, c *client, opts Options) error {
	body := map[string]any{"review_id": opts.ReviewID}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/lgtms/withdraw", body, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "unapproved %s\n", opts.ReviewID)
	return nil
}

func runReply(ctx context.Context, c *client, opts Options) error {
	q := url.Values{"review_id": []string{opts.ReviewID}}
	body := map[string]any{"body": opts.Message}
	path := "/repos/" + opts.RepoName + "/threads/" + opts.ThreadID + "/reply?" + q.Encode()
	if err := c.do(ctx, "POST", path, body, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "replied on %s\n", opts.ThreadID)
	return nil
}

func runResolve(ctx context.Context, c *client, opts Options) error {
	q := url.Values{"review_id": []string{opts.ReviewID}}
	path := "/repos/" + opts.RepoName + "/threads/" + opts.ThreadID + "/resolve?" + q.Encode()
	if err := c.do(ctx, "POST", path, map[string]any{}, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "resolved %s\n", opts.ThreadID)
	return nil
}

func runReviewers(ctx context.Context, c *client, opts Options) error {
	var out struct {
		Reviewers []struct {
			ULID   string `json:"ulid"`
			Handle string `json:"handle"`
			Name   string `json:"name"`
		} `json:"reviewers"`
	}
	if err := c.do(ctx, "GET", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID, nil, &out); err != nil {
		return err
	}
	if len(out.Reviewers) == 0 {
		fmt.Fprintln(opts.Stdout, "no reviewers")
		return nil
	}
	for _, r := range out.Reviewers {
		fmt.Fprintf(opts.Stdout, "%s\t%s\n", identityLabel(r.Handle, r.Name, r.ULID), render.SafeLine(r.ULID))
	}
	return nil
}

func runAddReviewer(ctx context.Context, c *client, opts Options) error {
	body := map[string]any{"reviewer_ulid": opts.Reviewer}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/reviewers", body, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "added reviewer %s on %s\n", opts.Reviewer, opts.ReviewID)
	return nil
}

func runRemoveReviewer(ctx context.Context, c *client, opts Options) error {
	path := "/repos/" + opts.RepoName + "/reviews/" + opts.ReviewID + "/reviewers/" + opts.Reviewer
	if err := c.do(ctx, "DELETE", path, nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "removed reviewer %s from %s\n", opts.Reviewer, opts.ReviewID)
	return nil
}
