package review

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/objectid"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

func fetchAggregate(ctx context.Context, c *client, opts Options) (*aggregateView, error) {
	// pr_comments: a review that mirrors a pull request lists the pull
	// request's discussion among its comments.
	q := url.Values{"pr_comments": {"1"}}
	if opts.Patchset > 0 {
		q.Set("view_patchset", fmt.Sprintf("%d", opts.Patchset))
	}
	if opts.Filter != "" {
		q.Set("filter", opts.Filter)
	}
	path := "/repos/" + opts.RepoName + "/reviews/" + opts.ReviewID
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out aggregateView
	if err := c.do(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	if err := out.checkObjectIDs(); err != nil {
		return nil, err
	}
	return &out, nil
}

// checkObjectIDs refuses a review whose commit ids are not object ids: gs
// passes them to git (diff, merge-base) as revisions.
func (a *aggregateView) checkObjectIDs() error {
	for _, ps := range a.Patchsets {
		what := fmt.Sprintf("%s patchset %d", a.ReviewID, ps.Num)
		if err := objectid.OptionalFromServer("the base of "+what, ps.BaseSHA); err != nil {
			return err
		}
		if err := objectid.OptionalFromServer("the tip of "+what, ps.TipSHA); err != nil {
			return err
		}
		for _, sha := range ps.CommitSHAs {
			if err := objectid.FromServer("a commit of "+what, sha); err != nil {
				return err
			}
		}
	}
	if a.Manifest != nil {
		if err := a.Manifest.Validate(); err != nil {
			return fmt.Errorf("the server sent an invalid stack manifest for %s: %w", a.ReviewID, err)
		}
	}
	return nil
}

func runShow(ctx context.Context, c *client, opts Options) error {
	agg, err := fetchAggregate(ctx, c, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "%s %s\n", render.SafeLine(agg.ReviewID), render.SafeLine(agg.Title))
	fmt.Fprintf(opts.Stdout, "status: %s\n", render.SafeLine(agg.Status))
	fmt.Fprintf(opts.Stdout, "branch: %s", render.SafeLine(agg.BranchName))
	if agg.BaseBranch != "" {
		fmt.Fprintf(opts.Stdout, " -> %s", render.SafeLine(agg.BaseBranch))
	}
	fmt.Fprintln(opts.Stdout)
	if agg.StackSize > 0 {
		fmt.Fprintf(opts.Stdout, "stack: %d/%d\n", agg.PositionInStack, agg.StackSize)
	}
	if agg.isPR() {
		fmt.Fprintf(opts.Stdout, "mirrors: %s (comments and approvals go there)\n", agg.prName())
	}
	if agg.DefaultMergeKind != "" {
		fmt.Fprintf(opts.Stdout, "strategy: %s\n", render.SafeLine(agg.DefaultMergeKind))
	}
	if len(agg.Reviewers) == 0 {
		fmt.Fprintln(opts.Stdout, "reviewers: none")
	} else {
		var labels []string
		for _, r := range agg.Reviewers {
			labels = append(labels, identityLabel(r.Handle, r.Name, r.ULID))
		}
		fmt.Fprintf(opts.Stdout, "reviewers: %s\n", strings.Join(labels, ", "))
	}
	if len(agg.Patchsets) == 0 {
		fmt.Fprintln(opts.Stdout, "patchsets: none")
	} else {
		fmt.Fprintln(opts.Stdout, "patchsets:")
		for _, ps := range agg.Patchsets {
			fmt.Fprintf(opts.Stdout, "  %d %s %s", ps.Num, render.PatchsetKind(ps.Kind), shortSHA(ps.TipSHA))
			if len(ps.CommitSHAs) > 0 {
				fmt.Fprintf(opts.Stdout, " (%d commit", len(ps.CommitSHAs))
				if len(ps.CommitSHAs) != 1 {
					fmt.Fprint(opts.Stdout, "s")
				}
				fmt.Fprint(opts.Stdout, ")")
			}
			if who := identityLabel(ps.PushedBy.Handle, ps.PushedBy.Name, ps.PushedBy.ULID); who != "" {
				fmt.Fprintf(opts.Stdout, " by %s", who)
			}
			fmt.Fprintln(opts.Stdout)
		}
	}
	if line := laneCILine(agg); line != "" {
		fmt.Fprint(opts.Stdout, line)
	}
	openThreads := 0
	for _, cm := range agg.Comments {
		if cm.ParentID == "" && !cm.Thread.Resolved {
			openThreads++
		}
	}
	fmt.Fprintf(opts.Stdout, "comments: %d", len(agg.Comments))
	if openThreads > 0 {
		fmt.Fprintf(opts.Stdout, " (%d unresolved thread", openThreads)
		if openThreads != 1 {
			fmt.Fprint(opts.Stdout, "s")
		}
		fmt.Fprint(opts.Stdout, ")")
	}
	fmt.Fprintln(opts.Stdout)
	if stat, err := diffStat(ctx, opts, agg); err == nil && stat != "" {
		fmt.Fprintf(opts.Stdout, "diffstat: %s\n", stat)
	}
	return nil
}

// laneCILine is gs review show's "ci:" line for a contributor's lane, whose
// CI runs on a maintainer's approval of one patchset, with the CI setup
// files an approval would run in the contributor's version; "" for any
// other review, or a lane with no approval to talk about.
func laneCILine(agg *aggregateView) string {
	ci := agg.laneCI()
	a := ci.Capabilities.CIApproval
	approval := func() string {
		if a == nil {
			return ""
		}
		where := fmt.Sprintf("patchset %d (%s)", a.Patchset, render.SafeLine(shortSHA(a.Tip)))
		if a.Patchset == 0 {
			where = render.SafeLine(shortSHA(a.Tip))
		}
		by := render.SafeLine(a.By)
		switch {
		case a.CancelledBy != "":
			return fmt.Sprintf("approval by %s on %s withdrawn by %s", by, where, render.SafeLine(a.CancelledBy))
		case a.Tip == ci.LatestTip():
			return fmt.Sprintf("approved by %s on %s", by, where)
		}
		latest := 0
		if n := len(ci.Patchsets); n > 0 {
			latest = ci.Patchsets[n-1].Num
		}
		return fmt.Sprintf("approved by %s on %s, not on patchset %d", by, where, latest)
	}()
	var line string
	switch ci.LaneCI() {
	case reviewclient.LaneCIApproved:
		return "ci: " + approval + "\n"
	case reviewclient.LaneCINeedsApproval:
		line = "needs approval"
	case reviewclient.LaneCIWaiting:
		line = "waiting for a maintainer to approve it"
	default:
		if approval == "" || !stackref.IsLaneKey(agg.BranchName) {
			return ""
		}
		return "ci: " + approval + "\n"
	}
	if approval != "" {
		line += "; " + approval
	}
	out := "ci: " + line + "\n"
	if files := ci.Capabilities.CIFiles; len(files) > 0 {
		out += "  changes the CI it runs:\n" + indent(ciFileLines(files), "  ")
	}
	return out
}

// indent puts prefix before every line of s.
func indent(s, prefix string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		b.WriteString(prefix + line)
	}
	return b.String()
}

func runDiff(ctx context.Context, c *client, opts Options) error {
	agg, err := fetchAggregate(ctx, c, opts)
	if err != nil {
		return err
	}
	ps, err := selectPatchset(agg, opts.Patchset)
	if err != nil {
		return err
	}
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	baseSHA, err := resolveDiffBase(ctx, wd, agg, ps)
	if err != nil {
		return fmt.Errorf("review diff: %w", err)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", wd, "diff", "--no-color", "--end-of-options", baseSHA, ps.TipSHA)
	// classifyDiffRunError matches git's English stderr; pin the locale so
	// classification is deterministic on localized systems.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Stdout = opts.Stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if stderr.Len() > 0 {
		os.Stderr.Write(stderr.Bytes())
	}
	if runErr != nil {
		return fmt.Errorf("review diff: %w", classifyDiffRunError(stderr.String(), baseSHA, ps.TipSHA, runErr))
	}
	return nil
}

// resolveDiffBase returns the left endpoint for a patchset diff. The server
// stores an empty BaseSHA sentinel for the bottom review of a stack (its base
// is wherever the branch forked off the base branch, which the manifest does
// not pin); resolve the sentinel locally as the merge-base of the patchset tip
// with the review's base branch, the same way the server-side diff views do.
// Upper reviews always carry a recorded BaseSHA (the tip of the review below)
// and are returned as-is.
func resolveDiffBase(ctx context.Context, wd string, agg *aggregateView, ps aggregatePatchset) (string, error) {
	if ps.BaseSHA != "" {
		return ps.BaseSHA, nil
	}
	if ps.TipSHA == "" {
		return "", fmt.Errorf("internal error: patchset %d of %s has no tip sha; this is a gs bug, fetching will not help", ps.Num, agg.ReviewID)
	}
	if agg.BaseBranch == "" {
		return "", fmt.Errorf("internal error: patchset %d of %s has no recorded base and the server reported no base branch; this is a gs bug, fetching will not help", ps.Num, agg.ReviewID)
	}
	// Prefer the remote-tracking ref: the local base branch may be stale or
	// absent in a linked worktree. Same order CollectCommits uses.
	var firstErr error
	for _, ref := range []string{"origin/" + agg.BaseBranch, "refs/heads/" + agg.BaseBranch} {
		out, err := exec.CommandContext(ctx, "git", "-C", wd, "merge-base", "--end-of-options", ps.TipSHA, ref).Output()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if mb := strings.TrimSpace(string(out)); mb != "" {
			return mb, nil
		}
	}
	return "", fmt.Errorf("cannot resolve the base of %s: no recorded base (bottom of stack) and no merge-base of %s with origin/%s or %s (run `git fetch origin` and retry): %w",
		agg.ReviewID, shortSHA(ps.TipSHA), agg.BaseBranch, agg.BaseBranch, firstErr)
}

// classifyDiffRunError maps a failed `git diff base tip` to an actionable
// error. Git reports a rev it cannot parse at all (empty string, not hex) as
// "ambiguous argument": that means gs built a malformed range, and no amount
// of fetching can help. A rev that parses but whose object is absent locally
// fails with "bad object" (or "unknown revision" mentioning the sha): that is
// the genuinely-fetchable case, so it keeps the fetch hint.
func classifyDiffRunError(stderr, baseSHA, tipSHA string, err error) error {
	if strings.Contains(stderr, "ambiguous argument") {
		return fmt.Errorf("internal error: malformed diff range %q..%q; this is a gs bug, fetching will not help: %w", shortSHA(baseSHA), shortSHA(tipSHA), err)
	}
	return fmt.Errorf("local git objects unavailable for %s..%s (run `git fetch origin` or `gs sync`): %w", shortSHA(baseSHA), shortSHA(tipSHA), err)
}

func selectPatchset(agg *aggregateView, n int) (aggregatePatchset, error) {
	var zero aggregatePatchset
	for i := len(agg.Patchsets) - 1; i >= 0; i-- {
		if n == 0 || agg.Patchsets[i].Num == n {
			return agg.Patchsets[i], nil
		}
	}
	if n > 0 {
		return zero, fmt.Errorf("unknown patchset %d on %s", n, agg.ReviewID)
	}
	return zero, fmt.Errorf("%s has no patchsets yet", agg.ReviewID)
}

func diffStat(ctx context.Context, opts Options, agg *aggregateView) (string, error) {
	ps, err := selectPatchset(agg, 0)
	if err != nil {
		return "", err
	}
	wd, err := workdir(opts)
	if err != nil {
		return "", err
	}
	baseSHA, err := resolveDiffBase(ctx, wd, agg, ps)
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "diff", "--shortstat", "--end-of-options", baseSHA, ps.TipSHA).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// identityLabel is how gs prints a person: their handle, else their
// display name, else their id, each escaped (the server sends all three).
func identityLabel(handle, name, ulid string) string {
	switch {
	case handle != "":
		return render.SafeLine(handle)
	case name != "":
		return render.SafeLine(name)
	default:
		return render.SafeLine(ulid)
	}
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func runComments(ctx context.Context, c *client, opts Options) error {
	out, err := fetchAggregate(ctx, c, opts)
	if err != nil {
		return err
	}
	prefixes := threadPrefixes(out.Comments)
	resolved := map[string]bool{}
	for _, cm := range out.Comments {
		if cm.ParentID == "" {
			resolved[cm.CommentID] = cm.Thread.Resolved
		}
	}
	for _, cm := range out.Comments {
		threadID := cm.CommentID
		if cm.ParentID != "" {
			threadID = cm.ParentID
		}
		if opts.Unresolved && resolved[threadID] {
			continue
		}
		id := prefixes[threadID]
		if cm.ParentID != "" {
			id += "/reply"
		}
		state := ""
		if cm.ParentID == "" {
			if cm.Thread.Resolved {
				state = "resolved"
			} else {
				state = "open"
			}
		}
		author := identityLabel(cm.Author.Handle, cm.Author.Name, cm.Author.ULID)
		if state != "" {
			fmt.Fprintf(opts.Stdout, "%s\t%s\t%s\t%s\t%s\n", id, state, author, render.Safe(commentWhere(cm)), render.Safe(cm.Body))
		} else {
			fmt.Fprintf(opts.Stdout, "%s\t%s\t%s\n", id, author, render.Safe(cm.Body))
		}
	}
	return nil
}

// commentWhere is where a thread root sits, for the comments listing:
// "a.go:12", "a.go:3-5", or just "a.go" for a file thread, with " (old)"
// for a line of the diff's base (a removed line) and " (outdated)" when
// the code moved under it. It reads the position on the viewed patchset
// while the thread still sits there, and the line it was written on
// otherwise. Review-wide threads have no place: "".
func commentWhere(cm aggregateComment) string {
	a := cm.Anchor
	if a.File == "" {
		return ""
	}
	pos, note := a, ""
	switch {
	case cm.Display != nil && cm.Display.Status == "active" && cm.Display.File != "":
		pos = *cm.Display
	case cm.Display != nil && cm.Display.Status != "" && cm.Display.Status != "active":
		note = " (outdated)"
	}
	where := pos.File
	if pos.StartLine > 0 {
		where += ":" + strconv.Itoa(pos.StartLine)
		if pos.EndLine > pos.StartLine {
			where += "-" + strconv.Itoa(pos.EndLine)
		}
	}
	if a.Side == "old" {
		where += " (old)"
	}
	return where + note
}

// threadPrefixes is the shortest unique prefix of each thread root's id,
// for the comments listing. A pull request's thread keeps its whole id
// (gh-rc-123): a cut one would read as another comment's.
func threadPrefixes(comments []aggregateComment) map[string]string {
	var roots []string
	out := map[string]string{}
	for _, cm := range comments {
		switch {
		case cm.ParentID != "" || cm.CommentID == "":
		case isPRThread(cm.CommentID):
			out[cm.CommentID] = cm.CommentID
		default:
			roots = append(roots, cm.CommentID)
		}
	}
	for _, id := range roots {
		out[id] = uniquePrefix(id, roots)
	}
	return out
}

func uniquePrefix(id string, ids []string) string {
	const minLen = 4
	for n := min(minLen, len(id)); n <= len(id); n++ {
		prefix := id[:n]
		count := 0
		for _, other := range ids {
			if strings.HasPrefix(other, prefix) {
				count++
			}
		}
		if count == 1 {
			return prefix
		}
	}
	return id
}
