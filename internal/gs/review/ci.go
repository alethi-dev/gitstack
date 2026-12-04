package review

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// ciResponse mirrors POST /reviews/{id}/ci (server source:
// internal/server/httpapi/reviews_ci.go).
type ciResponse struct {
	ReviewID         string           `json:"review_id"`
	TipSHA           string           `json:"tip_sha"`
	CIBranch         string           `json:"ci_branch"`
	AlreadyRequested bool             `json:"already_requested"`
	GitHubMirror     *mirrorPushEntry `json:"github_mirror"`
	// Builds are the builds the repo's CI integrations (Buildkite)
	// started or found; a server from before them sends none.
	Builds []ciBuild `json:"builds"`
	// CIApproval is set on a contributor's lane: the caller's approval of
	// CI on the tip. Rerun lists the failed GitHub runs an approved tip's
	// repeat request ran again.
	CIApproval *ciApproval `json:"ci_approval"`
	Rerun      []int64     `json:"rerun"`
}

// ciApproval is the approval a lane's /ci response names. Fresh: this
// request recorded it; false for a tip approved before.
type ciApproval struct {
	By       string `json:"by"`
	Tip      string `json:"tip"`
	Patchset int    `json:"patchset"`
	Fresh    bool   `json:"fresh"`
}

// ciBuild is one CI integration's build in a ciResponse.
type ciBuild struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Existing bool   `json:"existing"`
	// Retried: the tip's last run failed or was cancelled, and the server
	// ran it again.
	Retried bool `json:"retried"`
}

// runCI asks the server to run CI on the review's latest tip: GitHub CI on
// the tip pushed to the mirror as its own branch, and the repo's CI
// integrations. Idempotent: asking again for the same tip reports the
// existing request.
//
// On a contributor's lane the request is a maintainer's approval of CI on
// one tip, and the server refuses it (tip_moved) once the review has moved
// past that tip. The check ties the approval to the tip whose files gs
// printed: a refusal for changing CI setup files (ci_files_changed)
// records its tip (cishown.go), and --allow-ci-changes confirms that tip,
// never the latest one. A push after the refusal gets tip_moved, and the
// next plain run lists the new files. With no recorded tip gs names the
// latest tip the server shows, read just before, and confirms nothing.
// --tip names the shown tip by hand, for when gs could not record it. The
// local checkout is no guide here, since a maintainer can approve a lane
// they never checked out.
func runCI(ctx context.Context, c *client, opts Options) error {
	if opts.CICancel {
		return runCICancel(ctx, c, opts)
	}
	body := map[string]any{}
	shown := ""
	switch {
	case opts.AllowCIChanges && opts.CITip != "":
		tip, err := resolveCITip(ctx, c, opts)
		if err != nil {
			return err
		}
		shown = tip
	case opts.AllowCIChanges:
		shown = ciShownTip(c.cfg.Server, opts.RepoName, opts.ReviewID)
	}
	if shown != "" {
		body["tip_sha"] = shown
		body["confirm_ci_files"] = true
	} else {
		agg, err := fetchAggregate(ctx, c, Options{RepoName: opts.RepoName, ReviewID: opts.ReviewID})
		if err != nil {
			return err
		}
		if tip := latestTip(agg); tip != "" {
			body["tip_sha"] = tip
		}
	}
	r := render.New(opts.Stdout, opts.Render)
	var raw json.RawMessage
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/ci", body, &raw); err != nil {
		return ciRefusalErr(err, opts, c.cfg.Server)
	}
	// Approved: the shown tip did its job. A delete that fails leaves an
	// entry the server answers as already approved or tip_moved.
	_ = forgetCIShown(c.cfg.Server, opts.RepoName, opts.ReviewID)
	if r.JSON() {
		return writeRawJSON(opts, raw)
	}
	var out ciResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	verb := "CI requested for"
	switch a := out.CIApproval; {
	case a != nil && a.Fresh:
		verb = "approved CI for"
	case a != nil:
		verb = "CI already approved for"
	case out.AlreadyRequested:
		verb = "CI already requested for"
	}
	where := ""
	if out.CIBranch != "" {
		where = " " + r.Dim("(GitHub branch "+out.CIBranch+")")
	}
	fmt.Fprintf(opts.Stdout, "%s %s at %s%s\n", r.OK(verb), r.ID(render.SafeLine(out.ReviewID)), render.SafeLine(shortSHA(out.TipSHA)), where)
	for _, b := range out.Builds {
		state := "started"
		switch {
		case b.Retried:
			state = "retried"
		case b.Existing:
			state = "already started"
		}
		fmt.Fprintf(opts.Stdout, "  %s:%s %s %s\n", render.SafeLine(b.Kind), render.SafeLine(b.Name), state, r.Dim(render.SafeLine(b.URL)))
	}
	for _, id := range out.Rerun {
		fmt.Fprintf(opts.Stdout, "  GitHub run %d re-run\n", id)
	}
	if m := out.GitHubMirror; m != nil && m.State == "pending" {
		fmt.Fprintf(opts.Stdout, "%s\n", r.Dim("GitHub push still running"))
	}
	fmt.Fprintf(opts.Stdout, "next: gs submit %s once checks pass\n", render.SafeLine(out.ReviewID))
	return nil
}

// resolveCITip is the full SHA of opts.CITip. A full SHA is sent as it
// is. A short one is matched against the review's patchset tips, since
// the server compares whole SHAs; it is never replaced by the latest tip,
// so a tip the review has moved past still gets tip_moved.
func resolveCITip(ctx context.Context, c *client, opts Options) (string, error) {
	tip := strings.ToLower(strings.TrimSpace(opts.CITip))
	if len(tip) < 4 || strings.Trim(tip, "0123456789abcdef") != "" {
		return "", fmt.Errorf("--tip %q is not a commit SHA", opts.CITip)
	}
	if len(tip) >= 40 {
		return tip, nil
	}
	agg, err := fetchAggregate(ctx, c, Options{RepoName: opts.RepoName, ReviewID: opts.ReviewID})
	if err != nil {
		return "", err
	}
	var found []string
	for _, ps := range agg.Patchsets {
		if strings.HasPrefix(strings.ToLower(ps.TipSHA), tip) && !slices.Contains(found, ps.TipSHA) {
			found = append(found, ps.TipSHA)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no patchset of %s has tip %s", opts.ReviewID, tip)
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("--tip %s names more than one patchset tip of %s; give more of the SHA", tip, opts.ReviewID)
}

// ciCancelResponse mirrors POST /reviews/{id}/checks/cancel (server
// source: internal/server/httpapi/reviews_checks_cancel.go).
type ciCancelResponse struct {
	ReviewID  string        `json:"review_id"`
	TipSHA    string        `json:"tip_sha"`
	Cancelled []cancelledCI `json:"cancelled"`
	// ApprovalWithdrawn: the review is on a contributor's lane, and the
	// cancel took back the approval of the tip's CI.
	ApprovalWithdrawn bool `json:"ci_approval_withdrawn"`
}

// cancelledCI is one GitHub run or CI integration build a cancel stopped.
type cancelledCI struct {
	RunID    int64  `json:"run_id"`
	Name     string `json:"name"`
	Workflow string `json:"workflow"`
	Status   string `json:"status"`
	URL      string `json:"url"`
	// Kind is set for a CI integration's build (buildkite, webhook).
	Kind string `json:"kind"`
}

// runCICancel cancels the CI GitStack started on the review's latest tip
// (gs review ci --cancel): GitHub runs and CI integration builds. On a
// contributor's lane it also withdraws the approval of the tip's CI, so
// the tip runs again only on a new one.
func runCICancel(ctx context.Context, c *client, opts Options) error {
	var raw json.RawMessage
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/checks/cancel", map[string]any{}, &raw); err != nil {
		return err
	}
	r := render.New(opts.Stdout, opts.Render)
	if r.JSON() {
		return writeRawJSON(opts, raw)
	}
	var out ciCancelResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	switch {
	case out.ApprovalWithdrawn:
		fmt.Fprintf(opts.Stdout, "%s %s at %s, approval withdrawn\n", r.OK("cancelled CI for"), r.ID(render.SafeLine(out.ReviewID)), render.SafeLine(shortSHA(out.TipSHA)))
	case len(out.Cancelled) > 0:
		fmt.Fprintf(opts.Stdout, "%s %s at %s\n", r.OK("cancelled CI for"), r.ID(render.SafeLine(out.ReviewID)), render.SafeLine(shortSHA(out.TipSHA)))
	default:
		fmt.Fprintf(opts.Stdout, "no CI running on %s at %s\n", r.ID(render.SafeLine(out.ReviewID)), render.SafeLine(shortSHA(out.TipSHA)))
	}
	for _, run := range out.Cancelled {
		name, state := cmp.Or(run.Name, run.Workflow), "cancelled"
		if run.Kind != "" {
			name = run.Kind + ":" + run.Name
			if run.Status == "queued" {
				// Asked for, never sent: the build never started.
				state = "dropped"
			}
		}
		fmt.Fprintf(opts.Stdout, "  %s %s %s\n", render.SafeLine(name), state, r.Dim(render.SafeLine(run.URL)))
	}
	if out.ApprovalWithdrawn {
		fmt.Fprintf(opts.Stdout, "next: gs review ci %s to approve it again\n", render.SafeLine(out.ReviewID))
	}
	return nil
}

// writeRawJSON prints a server response as the command's --json document,
// every field the server sent included.
func writeRawJSON(opts Options, raw json.RawMessage) error {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return err
	}
	buf.WriteByte('\n')
	_, err := opts.Stdout.Write(buf.Bytes())
	return err
}

// ciRefusal is a gs review ci refusal worded for the CLI. It keeps the
// server's refusal underneath, so --json reports the server's code.
type ciRefusal struct {
	err  *apiResponseError
	text string
}

func (e *ciRefusal) Error() string { return e.text }
func (e *ciRefusal) Unwrap() error { return e.err }

// ciRefusalErr words the refusals of a lane's CI approval: who may approve
// (lane_ci_approval), a review that moved past the tip gs read
// (tip_moved), and a change to the CI it would run (ci_files_changed),
// whose warning and files it prints first. A ci_files_changed refusal
// records the tip it named for --allow-ci-changes, and tip_moved drops it.
// Anything else is returned as it is.
func ciRefusalErr(err error, opts Options, server string) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) {
		return err
	}
	id := opts.ReviewID
	switch apiErr.code {
	case "ci_files_changed":
		const warning = "this review changes the CI you are about to run"
		next := fmt.Sprintf("next: gs review diff %s, then gs review ci %s --allow-ci-changes", id, id)
		if werr := recordCIShown(server, opts.RepoName, id, apiErr.tipSHA); werr != nil && apiErr.tipSHA != "" {
			// --allow-ci-changes alone would refuse again: name the tip.
			next = fmt.Sprintf("warning: gs could not save which version it warned you about (%v)\n%s --tip %s", werr, next, shortSHA(apiErr.tipSHA))
		}
		files := ciFileLines(apiErr.ciFiles)
		r := render.New(opts.Stdout, opts.Render)
		if r.JSON() {
			// stdout holds JSON only: the files go in the error's message.
			return &ciRefusal{err: apiErr, text: warning + ":\n" + files + "CI not approved\n" + next}
		}
		fmt.Fprintf(opts.Stdout, "%s %s\n%s", r.Warn("warning:"), warning, files)
		return &ciRefusal{err: apiErr, text: "CI not approved\n" + next}
	case "lane_ci_approval":
		return &ciRefusal{err: apiErr, text: "a maintainer approves CI for a contributor's lane"}
	case "tip_moved":
		_ = forgetCIShown(server, opts.RepoName, id)
		var b strings.Builder
		b.WriteString(id + " moved to a new patchset")
		if apiErr.patchset > 0 && apiErr.tipSHA != "" {
			fmt.Fprintf(&b, " (%d, %s)", apiErr.patchset, shortSHA(apiErr.tipSHA))
		}
		fmt.Fprintf(&b, "; CI not approved\nnext: gs review diff %s, then gs review ci %s", id, id)
		return &ciRefusal{err: apiErr, text: b.String()}
	}
	return err
}

// ciFileLines lists CI setup files one per line, indented, with their
// added and removed line counts in a column:
//
//	.github/workflows/ci.yml  +3
//	.buildkite/pipeline.yml   +2 -1
//
// The paths come from the contributor's change, so they are made safe to
// print.
func ciFileLines(files []reviewclient.CIFile) string {
	width := 0
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = render.SafeLine(f.Path)
		width = max(width, utf8.RuneCountInString(paths[i]))
	}
	var b strings.Builder
	for i, f := range files {
		var counts []string
		if f.Added > 0 {
			counts = append(counts, fmt.Sprintf("+%d", f.Added))
		}
		if f.Removed > 0 {
			counts = append(counts, fmt.Sprintf("-%d", f.Removed))
		}
		if len(counts) == 0 {
			fmt.Fprintf(&b, "  %s\n", paths[i])
			continue
		}
		pad := strings.Repeat(" ", width-utf8.RuneCountInString(paths[i]))
		fmt.Fprintf(&b, "  %s%s  %s\n", paths[i], pad, strings.Join(counts, " "))
	}
	return b.String()
}
