package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/objectid"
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
// Without AnchorCommit, a file or line anchor names what the review page
// names for a comment on the patchset it shows (Patchset, else the
// latest): the patchset's tip, or for an old-side line the base the page
// draws that patchset's diff against. The server says which, so the
// comment needs no clone and never depends on the local checkout.
func runComment(ctx context.Context, c *client, opts Options) error {
	anchor, viewPS, err := buildCommentAnchor(ctx, c, opts)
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
	if viewPS > 0 {
		body["view_patchset"] = viewPS
	}
	// On a review that mirrors a pull request the server posts the
	// comment there and says so.
	var out struct {
		PRComment *struct {
			PRNumber int    `json:"pr_number"`
			Kind     string `json:"kind"`
		} `json:"pr_comment"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/submit", body, &out); err != nil {
		return withGitHubAuthNext(c, err)
	}
	if pr := out.PRComment; pr != nil {
		where := "on"
		if pr.Kind == "inline" {
			where = "inline on"
		}
		fmt.Fprintf(opts.Stdout, "commented %s GitHub pull request #%d (%s)\n", where, pr.PRNumber, opts.ReviewID)
		return nil
	}
	fmt.Fprintf(opts.Stdout, "comment %s on %s\n", cmtID, opts.ReviewID)
	return nil
}

// buildCommentAnchor constructs the anchor map from opts, and the
// patchset the comment views (opts.Patchset, or the one the anchor was
// resolved on; 0 sends none). Returns an error for bad inputs (--line
// without --file, malformed line spec, rev-parse of AnchorCommit fails,
// a line or file the patchset does not have).
func buildCommentAnchor(ctx context.Context, c *client, opts Options) (map[string]any, int, error) {
	if opts.AnchorFile == "" {
		if opts.AnchorLine != "" {
			return nil, 0, fmt.Errorf("--line requires --file")
		}
		return map[string]any{"kind": "review"}, opts.Patchset, nil
	}

	old := false
	switch opts.AnchorSide {
	case "", "new":
	case "old":
		if opts.AnchorLine == "" {
			return nil, 0, fmt.Errorf("--side old needs --line: only a line of the diff has an old side")
		}
		old = true
	default:
		return nil, 0, fmt.Errorf("--side %q: want new or old", opts.AnchorSide)
	}

	var start, end int
	if opts.AnchorLine != "" {
		var err error
		if start, end, err = parseLineSpec(opts.AnchorLine); err != nil {
			return nil, 0, err
		}
	}

	commit, viewPS := opts.AnchorCommit, opts.Patchset
	if commit == "" {
		target, err := patchsetAnchorTarget(ctx, c, opts, old)
		if err != nil {
			return nil, 0, err
		}
		if end > 0 {
			if err := target.checkLines(ctx, c, opts, end); err != nil {
				return nil, 0, err
			}
		}
		commit, viewPS = target.commit, target.patchset
	} else {
		// Resolve user-provided commit-ish to a full SHA.
		out, err := exec.CommandContext(ctx, "git", "rev-parse", "--verify", commit+"^{commit}").Output()
		if err != nil {
			return nil, 0, fmt.Errorf("rev-parse %q: %w", commit, err)
		}
		commit = strings.TrimSpace(string(out))
	}

	if opts.AnchorLine == "" {
		return map[string]any{
			"kind":       "file",
			"commit_sha": commit,
			"file":       opts.AnchorFile,
		}, viewPS, nil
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
	return anchor, viewPS, nil
}

// anchorTarget is the commit a comment's lines count in, on one patchset.
type anchorTarget struct {
	commit   string
	patchset int
	reviewID string
	old      bool
}

// patchsetAnchorTarget asks the server for the commit the review page
// anchors a comment to on opts.Patchset (else the latest): the
// patchset's tip, or with old the base the page draws its diff against.
func patchsetAnchorTarget(ctx context.Context, c *client, opts Options, old bool) (anchorTarget, error) {
	agg, err := fetchAggregate(ctx, c, opts)
	if err != nil {
		return anchorTarget{}, err
	}
	ps, err := selectPatchset(agg, opts.Patchset)
	if err != nil {
		return anchorTarget{}, err
	}
	t := anchorTarget{commit: ps.TipSHA, patchset: ps.Num, reviewID: opts.ReviewID, old: old}
	if !old {
		return t, nil
	}
	// The review diff of one file names the base the page draws it
	// against, as it does for the page's own old-side comments.
	q := url.Values{"file": {opts.AnchorFile}, "patchset": {strconv.Itoa(ps.Num)}}
	var fd struct {
		BaseSHA string `json:"base_sha"`
	}
	err = c.do(ctx, "GET", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/diff?"+q.Encode(), nil, &fd)
	var apiErr *apiResponseError
	if errors.As(err, &apiErr) && apiErr.code == "file_not_in_diff" {
		return anchorTarget{}, fmt.Errorf("--side old: %s does not change %s, so its diff has no old side for it", t.where(), render.SafeLine(opts.AnchorFile))
	}
	if err != nil {
		return anchorTarget{}, fmt.Errorf("--side old: %w", err)
	}
	if err := objectid.FromServer("the diff base of "+t.where(), fd.BaseSHA); err != nil {
		return anchorTarget{}, err
	}
	t.commit = fd.BaseSHA
	return t, nil
}

// where names the target's patchset for a message.
func (t anchorTarget) where() string {
	return fmt.Sprintf("%s patchset %d", t.reviewID, t.patchset)
}

// checkLines refuses a line span ending at end that opts.AnchorFile does
// not reach at the target commit, or a file the commit does not have:
// the server would take the anchor and show it on no line.
func (t anchorTarget) checkLines(ctx context.Context, c *client, opts Options, end int) error {
	file := render.SafeLine(opts.AnchorFile)
	body, err := c.blob(ctx, opts.RepoName, t.commit, opts.AnchorFile)
	var apiErr *apiResponseError
	if errors.As(err, &apiErr) && (apiErr.code == "path_not_found" || apiErr.code == "not_a_blob") {
		if t.old {
			return fmt.Errorf("--file %s: the base of %s's diff has no such file (--side old counts lines of the file before the change)", file, t.where())
		}
		return fmt.Errorf("--file %s: %s has no such file", file, t.where())
	}
	if err != nil {
		return fmt.Errorf("read %s at %s: %w", file, t.where(), err)
	}
	if n := countLines(body); end > n {
		if t.old {
			return fmt.Errorf("--line %s: %s has %d lines in the base of %s's diff (--side old)", opts.AnchorLine, file, n, t.where())
		}
		return fmt.Errorf("--line %s: %s has %d lines in %s", opts.AnchorLine, file, n, t.where())
	}
	return nil
}

// countLines counts the lines of a file's content: a last line without a
// newline counts too.
func countLines(b []byte) int {
	n := bytes.Count(b, []byte("\n"))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return n
}

// blob reads the raw bytes of path at commit in repo (ns/name).
func (c *client) blob(ctx context.Context, repo, commit, path string) ([]byte, error) {
	segs := strings.Split(path, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	endpoint := c.cfg.Server + "/api/v1/repos/" + repo + "/blob/" + url.PathEscape(commit) + "/" + strings.Join(segs, "/") + "?raw=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, gshttp.WrapConnErr(err, c.cfg.Server, "GET blob")
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		return nil, apiError(res.StatusCode, body)
	}
	return body, nil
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
	// A review that mirrors a pull request is approved on GitHub. If the
	// review can't be read, the submit below reports why.
	if agg, err := fetchAggregate(ctx, c, opts); err == nil && agg.isPR() {
		return runPRApprove(ctx, c, opts, agg)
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
		return agentLGTMNext(err)
	}
	note := ""
	if out.LGTM != nil && !out.LGTM.Counts {
		note = " (" + uncountedLGTM(out.LGTM.Reason) + ")"
	}
	fmt.Fprintf(opts.Stdout, "approved %s%s\n", opts.ReviewID, note)
	return nil
}

// agentLGTMNext adds the server's next step to an LGTM write refused for
// an agent token: agent_own_review (its own account wrote the review) or
// person_lgtm (it would replace or withdraw its person's LGTM). Any other
// error is returned as it is.
func agentLGTMNext(err error) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || (apiErr.code != "agent_own_review" && apiErr.code != "person_lgtm") || apiErr.requiredAction == "" {
		return err
	}
	return fmt.Errorf("%w\nnext: %s", err, apiErr.requiredAction)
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
		return agentLGTMNext(err)
	}
	fmt.Fprintf(opts.Stdout, "unapproved %s\n", opts.ReviewID)
	return nil
}

func runReply(ctx context.Context, c *client, opts Options) error {
	if isPRThread(opts.ThreadID) {
		return runPRReply(ctx, c, opts)
	}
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
	if isPRThread(opts.ThreadID) {
		return fmt.Errorf("%s is a thread of the pull request on GitHub: resolve it there (GitStack does not mirror whether a GitHub thread is resolved)", render.SafeLine(opts.ThreadID))
	}
	q := url.Values{"review_id": []string{opts.ReviewID}}
	path := "/repos/" + opts.RepoName + "/threads/" + opts.ThreadID + "/resolve?" + q.Encode()
	if err := c.do(ctx, "POST", path, map[string]any{}, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "resolved %s\n", opts.ThreadID)
	return nil
}

// reviewerState is one entry of a review's reviewer_states, as gs
// prints it.
type reviewerState struct {
	Key    string `json:"key"`
	Kind   string `json:"kind"`
	Person *struct {
		ULID   string `json:"ulid"`
		Handle string `json:"handle"`
		Name   string `json:"name"`
	} `json:"person"`
	Group *struct {
		Name string `json:"name"`
		Size int    `json:"size"`
	} `json:"group"`
	Requested bool   `json:"requested"`
	State     string `json:"state"`
	Source    string `json:"source"`
	Override  string `json:"override"`
	MetBy     *struct {
		Handle string `json:"handle"`
	} `json:"met_by"`
}

func runReviewers(ctx context.Context, c *client, opts Options) error {
	var out struct {
		Reviewers []struct {
			ULID   string `json:"ulid"`
			Handle string `json:"handle"`
			Name   string `json:"name"`
		} `json:"reviewers"`
		// ReviewerStates is nil from a server older than reviewer groups.
		ReviewerStates  []reviewerState `json:"reviewer_states"`
		PolicyReviewers bool            `json:"policy_reviewers"`
	}
	if err := c.do(ctx, "GET", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID, nil, &out); err != nil {
		return err
	}
	if out.ReviewerStates == nil {
		if len(out.Reviewers) == 0 {
			fmt.Fprintln(opts.Stdout, "no reviewers")
			return nil
		}
		for _, r := range out.Reviewers {
			fmt.Fprintf(opts.Stdout, "%s\t%s\n", identityLabel(r.Handle, r.Name, r.ULID), render.SafeLine(r.ULID))
		}
		return nil
	}
	requested := 0
	for _, r := range out.ReviewerStates {
		if !r.Requested {
			continue
		}
		requested++
		fmt.Fprintln(opts.Stdout, reviewerStateLine(r))
	}
	if requested == 0 {
		fmt.Fprintln(opts.Stdout, "no reviewers")
	}
	if out.PolicyReviewers && requested > 0 {
		fmt.Fprintln(opts.Stdout, "the repo's policy.star requires their LGTMs (reviewers())")
	}
	return nil
}

// reviewerStateLine is one requested reviewer: who, where they stand,
// and what is particular to this review.
func reviewerStateLine(r reviewerState) string {
	label, id := render.SafeLine(r.Key), render.SafeLine(r.Key)
	switch {
	case r.Group != nil:
		label = render.SafeLine(r.Group.Name) + " (group of " + strconv.Itoa(r.Group.Size) + ")"
	case r.Person != nil:
		label = identityLabel(r.Person.Handle, r.Person.Name, r.Person.ULID)
	}
	state := strings.ReplaceAll(render.SafeLine(r.State), "_", " ")
	if r.MetBy != nil && r.MetBy.Handle != "" {
		state += " by " + render.SafeLine(r.MetBy.Handle)
	}
	var notes []string
	switch r.Override {
	case "add":
		notes = append(notes, "this review only")
	case "remove":
		notes = append(notes, "removed on this review")
	}
	if r.Source == "github" {
		notes = append(notes, "requested on GitHub")
	}
	line := label + "\t" + state + "\t" + id
	if len(notes) > 0 {
		line += "\t" + strings.Join(notes, ", ")
	}
	return line
}

// reviewerEdit is the server's answer to a reviewer change. Changed is nil
// from a server older than stack reviewers, which changed the one review.
type reviewerEdit struct {
	Changed []string `json:"changed"`
	Skipped []struct {
		ReviewID string `json:"review_id"`
		Reviewer string `json:"reviewer"`
		Reason   string `json:"reason"`
	} `json:"skipped"`
}

// reviewerScope is opts' scope, "stack" when unset.
func reviewerScope(opts Options) string {
	if opts.ReviewerScope == "" {
		return "stack"
	}
	return opts.ReviewerScope
}

func runAddReviewer(ctx context.Context, c *client, opts Options) error {
	// reviewer_ulid is the field servers before stack reviewers read.
	body := map[string]any{"reviewer": opts.Reviewer, "reviewer_ulid": opts.Reviewer, "scope": reviewerScope(opts)}
	var out reviewerEdit
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/reviewers", body, &out); err != nil {
		return err
	}
	printReviewerEdit(opts, "added", "on", out)
	return nil
}

func runRemoveReviewer(ctx context.Context, c *client, opts Options) error {
	path := "/repos/" + opts.RepoName + "/reviews/" + opts.ReviewID + "/reviewers/" + url.PathEscape(opts.Reviewer) +
		"?scope=" + url.QueryEscape(reviewerScope(opts))
	var out reviewerEdit
	if err := c.do(ctx, "DELETE", path, nil, &out); err != nil {
		return err
	}
	printReviewerEdit(opts, "removed", "from", out)
	return nil
}

func runResetReviewers(ctx context.Context, c *client, opts Options) error {
	var out reviewerEdit
	if err := c.do(ctx, "DELETE", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/reviewer-overrides", nil, &out); err != nil {
		return err
	}
	switch {
	case len(out.Changed) == 0 && len(out.Skipped) > 0:
		fmt.Fprintf(opts.Stdout, "%s keeps reviewers of its own that it may not drop\n", opts.ReviewID)
	case len(out.Changed) == 0:
		fmt.Fprintf(opts.Stdout, "%s already follows its stack's reviewers\n", opts.ReviewID)
	default:
		fmt.Fprintf(opts.Stdout, "%s follows its stack's reviewers again\n", opts.ReviewID)
	}
	printSkipped(opts, out)
	return nil
}

// printReviewerEdit says which reviews a change reached and which it
// skipped, and why.
func printReviewerEdit(opts Options, verb, prep string, out reviewerEdit) {
	who := render.SafeLine(opts.Reviewer)
	switch {
	case out.Changed == nil:
		fmt.Fprintf(opts.Stdout, "%s reviewer %s %s %s\n", verb, who, prep, opts.ReviewID)
	case len(out.Changed) == 0 && len(out.Skipped) > 0:
		fmt.Fprintf(opts.Stdout, "%s reviewer %s %s no review\n", verb, who, prep)
	case len(out.Changed) == 0:
		fmt.Fprintf(opts.Stdout, "no change: %s\n", who)
	default:
		fmt.Fprintf(opts.Stdout, "%s reviewer %s %s %s\n", verb, who, prep, render.SafeLine(strings.Join(out.Changed, ", ")))
	}
	printSkipped(opts, out)
}

func printSkipped(opts Options, out reviewerEdit) {
	for _, s := range out.Skipped {
		why := s.Reason
		switch s.Reason {
		case "reviewers_policy":
			why = "its policy requires its requested reviewers, so only a repo admin removes them"
		case "github":
			why = "GitHub requested them on the pull request; change it there"
		case "override":
			why = "it sets this reviewer itself (gs review reviewers " + s.ReviewID + " --reset)"
		}
		who := strings.TrimPrefix(s.Reviewer, "policy:")
		fmt.Fprintf(opts.Stdout, "skipped %s for %s: %s\n", render.SafeLine(s.ReviewID), render.SafeLine(who), render.SafeLine(why))
	}
}
