// Package stack implements `gs stack`, the visual top-to-bottom view of the
// reviews on the current branch with derived state tags.
package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/automerge"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// stackJSON is the machine-readable form of the stack view (top → bottom).
type stackJSON struct {
	Branch      string         `json:"branch"`
	Lane        string         `json:"lane,omitempty"`
	Base        string         `json:"base,omitempty"`
	Description string         `json:"description,omitempty"`
	Head        string         `json:"head_review,omitempty"`
	Reviews     []stackRowJSON `json:"reviews"`
	Fixes       []string       `json:"fixes,omitempty"`
	// IssueRequired: the landing policy needs the stack to name an issue.
	IssueRequired bool `json:"issue_required,omitempty"`
	// IssueBypass: the caller may land without it, as owner.
	IssueBypass bool `json:"issue_bypass,omitempty"`
	// Automerge is null when the server did not report the flag.
	Automerge        *bool    `json:"automerge"`
	AutomergePending bool     `json:"automerge_pending,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
	NextHint         string   `json:"next,omitempty"`
	// ReadyThrough is the stack's top ready review, "" when nothing is
	// ready; omitted when the server has no ready lines.
	ReadyThrough *string `json:"ready_through,omitempty"`
}

// stackRowJSON mirrors a rendered row. lgtm and open_threads are nullable on
// purpose: null means the count is unknown, which a plain 0 cannot express.
// Consumers that treat null as 0 are no worse off than before; ones that check
// for null can tell a degraded view from a real zero. The same reviews are
// named in the top-level warnings array.
type stackRowJSON struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	State       string `json:"state"`
	Patch       int    `json:"patch"`
	LGTMCount   *int   `json:"lgtm"`
	OpenThreads *int   `json:"open_threads"`
	ChecksState string `json:"checks_state,omitempty"`
	// Approval is what the review still needs under the repo's approval
	// policy, when that is more than one plain LGTM.
	Approval string `json:"approval,omitempty"`
	// CI is where CI stands on the open top of a contributor's lane
	// (needs_approval: the caller may approve it; waiting_on_maintainer;
	// approved), and CIApproval the lane review's newest approval.
	CI         reviewclient.LaneCIState `json:"ci,omitempty"`
	CIApproval *reviewclient.CIApproval `json:"ci_approval,omitempty"`
	Head       bool                     `json:"head"`
	// Ready: the review is at or below the stack's ready line (the text
	// view tags the others draft); omitted when the server has no ready
	// lines. State stays the review's approval state either way.
	Ready *bool `json:"ready,omitempty"`
	// PolicyWarnings are the repo's policy.star warn() messages.
	PolicyWarnings []string `json:"policy_warnings,omitempty"`
	// PolicyNeeds are what the review lacks, when it lacks more than one
	// thing or a policy.star block stops it.
	PolicyNeeds []reviewclient.Need `json:"policy_needs,omitempty"`
	// SelfApproved are the handles of authors whose own LGTM counted on
	// what their agent pushed (lgtms(self = True)).
	SelfApproved []string `json:"self_approved,omitempty"`
}

// jsonCount renders a count as a number when the server reported it and as
// JSON null when it did not.
func jsonCount(c signalCount) *int {
	if c.Unknown() {
		return nil
	}
	n := c.Value()
	return &n
}

// emit writes the view as JSON or as the compact text form.
func emit(rd *render.Renderer, v view) error {
	if rd.JSON() {
		out := stackJSON{Branch: v.Branch, Lane: v.Lane, Base: v.BaseBranch, Description: v.Description, Head: v.HeadReviewID, Fixes: v.Fixes, IssueRequired: v.IssueRequired, IssueBypass: v.IssueBypass, Warnings: v.Warnings, NextHint: v.NextHint,
			Automerge: v.Automerge, AutomergePending: v.AutomergePending, ReadyThrough: v.ReadyThrough}
		for _, r := range v.Reviews {
			out.Reviews = append(out.Reviews, stackRowJSON{
				ID: r.ID, Title: r.Title, State: r.Tag, Patch: r.Patch,
				LGTMCount: jsonCount(r.LGTMCount), OpenThreads: jsonCount(r.OpenThreads),
				Head: r.ID == v.HeadReviewID, ChecksState: r.ChecksState, Approval: r.Approval,
				CI: r.LaneCI, CIApproval: r.CIApproval, PolicyWarnings: r.PolicyWarnings, PolicyNeeds: r.PolicyNeeds,
				SelfApproved: r.SelfApproved, Ready: r.Ready,
			})
		}
		return json.NewEncoder(rd.Out()).Encode(out)
	}
	_, err := io.WriteString(rd.Out(), renderStack(rd, v))
	return err
}

// reviewSignals reads one review's signals off its summary. A count the
// server did not report is unknown, never zero, and it comes with a warning
// line naming the review: substituting zero is what let a missing signal
// render as a confident and wrong review state.
func reviewSignals(rev reviewclient.ReviewSummary, reviewID string) (lgtms, openThreads signalCount, warnings []string) {
	if rev.LGTMCount != nil {
		lgtms = fetched(*rev.LGTMCount)
	}
	if rev.OpenThreads != nil {
		openThreads = fetched(*rev.OpenThreads)
	}
	switch {
	case lgtms.Unknown() && openThreads.Unknown():
		warnings = append(warnings, reviewID+": the server did not report LGTM or open thread counts")
	case lgtms.Unknown():
		warnings = append(warnings, reviewID+": the server did not report the LGTM count")
	case openThreads.Unknown():
		warnings = append(warnings, reviewID+": the server did not report the open thread count")
	}
	return lgtms, openThreads, warnings
}

// CommitInfo describes a single commit in the stack for the --commits view.
type CommitInfo struct {
	Num      int    // 1-based, bottom-up. c1 = oldest.
	SHA      string // full sha
	Subject  string // first line of commit message
	ReviewID string // canonical R<n>, or "" if uncovered
}

// CollectCommits walks <base>..<stack-tip> and assigns c<n> numbers
// bottom-up, mapping each commit to a review via the manifest's slice
// boundaries. Returns commits oldest-first.
//
// The base is the merge-base with the stack's base branch (origin/<base>,
// falling back to the local <base>; see internal/gs/stackbase). When HEAD
// is detached at a mid-stack review, the stack tip is the remembered branch tip
// rather than HEAD, so the full stack still renders. When the manifest is nil
// or empty, commits are still returned and marked uncovered so `gs stack
// --commits` remains useful before the first review is carved.
func CollectCommits(ctx context.Context, wd string, m *manifest.Manifest) ([]CommitInfo, error) {
	tipRef := collectTipRef(ctx, wd, m)
	branch := ""
	if m != nil {
		branch = m.Branch
	}
	if branch == "" {
		branch, _ = manifest.CurrentBranch(ctx, wd)
	}
	base := stackbase.ForManifest(ctx, wd, "origin", branch, m)

	// Walk commits from origin/<base>..stack-tip (or best merge-base we can
	// find). Use git rev-list <merge-base>..<tip> to get commits in
	// oldest-first order.
	baseOut, err := exec.CommandContext(ctx, "git", "-C", wd,
		"merge-base", tipRef, "origin/"+base).Output()
	if err != nil {
		// Fallback: try the local base branch directly
		baseOut, err = exec.CommandContext(ctx, "git", "-C", wd,
			"merge-base", tipRef, base).Output()
		if err != nil {
			if serr := stackbase.CheckSeeded(ctx, wd, "origin"); serr != nil {
				return nil, serr
			}
			return nil, fmt.Errorf("CollectCommits: could not find merge-base: %w", err)
		}
	}
	mergeBase := strings.TrimSpace(string(baseOut))

	// git rev-list --reverse <base>..<tip> gives oldest-first SHAs
	shaOut, err := exec.CommandContext(ctx, "git", "-C", wd,
		"rev-list", "--reverse", mergeBase+".."+tipRef).Output()
	if err != nil {
		return nil, fmt.Errorf("CollectCommits: rev-list: %w", err)
	}
	shas := strings.Fields(strings.TrimSpace(string(shaOut)))
	if len(shas) == 0 {
		return nil, nil
	}

	// Fetch subjects in one shot using --format
	logOut, err := exec.CommandContext(ctx, "git", "-C", wd,
		"log", "--reverse", "--format=%H %s", mergeBase+".."+tipRef).Output()
	if err != nil {
		return nil, fmt.Errorf("CollectCommits: log: %w", err)
	}

	type shaSubject struct {
		sha     string
		subject string
	}
	var commits []shaSubject
	for _, line := range strings.Split(strings.TrimSpace(string(logOut)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		sha := parts[0]
		subj := ""
		if len(parts) == 2 {
			subj = parts[1]
		}
		commits = append(commits, shaSubject{sha: sha, subject: subj})
	}

	// The manifest's Reviews slice is bottom-up: Reviews[0] covers commits
	// from the base up to Reviews[0].TipSHA, Reviews[1] covers from there up
	// to Reviews[1].TipSHA, etc. Assign ReviewIDs by walking the reviews in
	// order until each tip SHA is reached.
	var reviews []manifest.ManifestRow
	if m != nil {
		reviews = m.Reviews
	}

	result := make([]CommitInfo, 0, len(commits))
	reviewIdx := 0

	for i, c := range commits {
		var rid string
		if reviewIdx < len(reviews) {
			rid = reviews[reviewIdx].ReviewID
		}
		result = append(result, CommitInfo{
			Num:      i + 1,
			SHA:      c.sha,
			Subject:  c.subject,
			ReviewID: rid,
		})
		// If this commit's SHA is the tip of the current review, advance to next review.
		if reviewIdx < len(reviews) && c.sha == reviews[reviewIdx].TipSHA {
			reviewIdx++
		}
	}

	return result, nil
}

func collectTipRef(ctx context.Context, wd string, m *manifest.Manifest) string {
	if _, err := exec.CommandContext(ctx, "git", "-C", wd, "symbolic-ref", "--quiet", "--short", "HEAD").Output(); err == nil {
		return "HEAD"
	}

	branch := ""
	if m != nil {
		branch = m.Branch
	}
	if branch == "" {
		branch, _ = manifest.LoadLastBranch(wd)
	}
	if branch == "" {
		return "HEAD"
	}

	ref := "refs/heads/" + branch
	if err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", ref+"^{commit}").Run(); err != nil {
		return "HEAD"
	}
	return ref
}

func Run(ctx context.Context, cfg *config.Config, repo, workdir string, rd *render.Renderer) error {
	branch, err := manifest.CurrentBranch(ctx, workdir)
	if err != nil {
		return err
	}
	c := reviewclient.New(cfg)
	// The stack view is the one caller that renders LGTM and thread counts,
	// so it is the one that asks the server to compute them.
	bm, err := reviewclient.FetchBranchWithSignals(ctx, c, repo, branch)
	v := view{Branch: branch, Banner: recoveryBanner(ctx, workdir)}
	if t := lane.For(ctx, workdir, branch); t.IsLane() {
		v.Lane = laneName(t, bm)
	}
	var serverManifest *manifest.Manifest
	if bm != nil {
		serverManifest = bm.Manifest
	}
	v.BaseBranch = stackbase.ForManifest(ctx, workdir, "origin", branch, serverManifest)
	v.OffTrunk = v.BaseBranch != trunk.DefaultBranch(ctx, workdir, "origin")
	if err != nil {
		if reviewclient.IsErrorCode(err, "branch_not_found") {
			v.NoReviews = true
			v.BranchMissing = true
			return emit(rd, v)
		}
		return err
	}
	if bm != nil {
		v.Description = bm.Description
	}
	if bm == nil || bm.Manifest == nil || len(bm.Manifest.Reviews) == 0 {
		v.NoReviews = true
		return emit(rd, v)
	}
	v.Fixes = bm.Manifest.Fixes
	v.IssueRequired = bm.IssueRequired
	v.IssueBypass = bm.IssueBypass
	if bm.Issues != nil {
		// The server's links, spelled with each tracker's prefix as it is
		// now; the manifest keeps --fixes as typed.
		v.Fixes = bm.Issues
	}
	v.Automerge = bm.Automerge
	v.AutomergePending = automerge.Pending(ctx, workdir, branch)
	v.ReadyThrough = bm.ReadyThrough

	headSHA, _ := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "HEAD").Output()
	head := strings.TrimSpace(string(headSHA))
	// Use LoadForBranch so a manifest written for a different branch (left
	// behind by a branch switch in the same clone) is treated as absent
	// rather than misrendered as the current branch's stack.
	lm, lmErr := manifest.LoadForBranch(workdir, branch)
	if lmErr != nil {
		// Ignore both "not found" and branch-mismatch — the server's view is
		// authoritative for rendering; the local manifest only adds the
		// pending detection. Surface other errors.
		var bme *manifest.BranchMismatchError
		if !errors.Is(lmErr, manifest.ErrNotFound) && !errors.As(lmErr, &bme) {
			return lmErr
		}
		lm = nil
	}

	// Per-review pending detection: compare each review's local manifest TipSHA
	// against the server's manifest TipSHA. A mismatch means the user has
	// commits / rebases not yet pushed. Captures the transitive case where
	// amending R1 rebases R2 — R2's local tip moves too.
	localTip := map[string]string{}
	if lm != nil {
		for _, lr := range lm.Reviews {
			localTip[lr.ReviewID] = lr.TipSHA
		}
	}
	serverTip := map[string]string{}
	for _, sr := range bm.Manifest.Reviews {
		serverTip[sr.ReviewID] = sr.TipSHA
	}
	anyPending := false

	byID := make(map[string]reviewclient.ReviewSummary, len(bm.Reviews))
	for _, r := range bm.Reviews {
		byID[r.ReviewID] = r
	}

	rows := bm.Manifest.Reviews
	for i := len(rows) - 1; i >= 0; i-- {
		mrow := rows[i]
		rev := byID[mrow.ReviewID]
		if rev.Status == "landed" || rev.Status == "abandoned" {
			continue
		}
		patch, _ := lastPatch(rev)
		lgtmCount, open, warnings := reviewSignals(rev, mrow.ReviewID)
		v.Warnings = append(v.Warnings, warnings...)

		pending := false
		if lt, ok := localTip[mrow.ReviewID]; ok && lt != "" && lt != serverTip[mrow.ReviewID] {
			pending = true
			anyPending = true
		}

		tag := deriveTag(signals{
			ServerStatus:    rev.Status,
			HasLocalPending: pending,
			OpenThreads:     open,
			LGTMs:           lgtmCount,
			Approval:        rev.Approval,
		})

		row := reviewRow{
			ID: mrow.ReviewID, Title: rev.Title, Tag: tag,
			Patch: patch, LGTMCount: lgtmCount, OpenThreads: open, ChecksState: rev.ChecksState,
			Approval: approvalNote(rev.Approval), OwnerLand: ownerLands(rev.Approval), SoleOwnerFix: soleOwnerLands(rev.Approval),
			Ready: readyOf(bm, rev),
		}
		if rev.Status == "open" && rev.Approval != nil {
			row.PolicyWarnings = rev.Approval.Warnings
			row.PolicyNeeds = policyNeeds(rev.Approval)
			row.SelfApproved = rev.Approval.SelfApproved
		}
		if rev.Status == "open" && !lgtmCount.Unknown() {
			row.Approved = approvedBy(lgtmCount, rev.Approval)
			if !row.Approved {
				row.ApproveHint = approveHint(row.ID, rev.Approval)
			}
		}
		row.MayLand = rev.MayLand
		v.Reviews = append(v.Reviews, row)
		if lm != nil {
			for _, lr := range lm.Reviews {
				if lr.ReviewID == row.ID && lr.TipSHA == head {
					v.HeadReviewID = row.ID
				}
			}
		}
	}
	if v.HeadReviewID == "" && len(v.Reviews) > 0 {
		v.HeadReviewID = v.Reviews[0].ID
	}

	if v.Lane != "" && len(v.Reviews) > 0 {
		// A lane's CI runs on a maintainer's approval of its top review,
		// which only that review's own read says.
		applyLaneCI(&v.Reviews[0], fetchLaneCI(ctx, c, repo, v.Reviews[0].ID))
	}

	v.BaseSHA, _ = shortBaseSHA(ctx, workdir, v.BaseBranch)
	v.NextHint = computeNextHint(v.Reviews, anyPending, bm.ChecksDispatch)
	if v.IssueRequired && len(v.Fixes) == 0 {
		v.NextHint = issueHint(v.NextHint, v.IssueBypass)
	}
	if hint := laneCIHint(v.Reviews, v.Lane != "", anyPending); hint != "" {
		v.NextHint = hint
	}

	return emit(rd, v)
}

// readyOf is whether rev, an open review of bm's stack, is at or below its
// ready line; nil from a server with no ready lines.
func readyOf(bm *reviewclient.BranchManifest, rev reviewclient.ReviewSummary) *bool {
	if bm.ReadyThrough == nil || rev.Ready == nil {
		return nil
	}
	ready := *rev.Ready
	return &ready
}

// RunCommits implements `gs stack --commits`. It collects commits from the
// local manifest and renders the per-commit coverage view.
func RunCommits(ctx context.Context, cfg *config.Config, repo, workdir string, rd *render.Renderer) error {
	w := rd.Out()
	branch, err := manifest.CurrentBranch(ctx, workdir)
	if err != nil {
		return err
	}

	// Load local manifest for commit mapping.
	lm, err := manifest.LoadForBranch(workdir, branch)
	if err != nil {
		var bme *manifest.BranchMismatchError
		if errors.Is(err, manifest.ErrNotFound) || errors.As(err, &bme) {
			lm = nil
		} else {
			return err
		}
	}

	commits, err := CollectCommits(ctx, workdir, lm)
	if err != nil {
		return err
	}

	// Fetch review metadata from server for tags and titles.
	c := reviewclient.New(cfg)
	bm, err := reviewclient.FetchBranch(ctx, c, repo, branch)
	if err != nil && !reviewclient.IsErrorCode(err, "branch_not_found") {
		return err
	}

	var rows []reviewRow
	if bm != nil && bm.Manifest != nil {
		byID := make(map[string]reviewclient.ReviewSummary, len(bm.Reviews))
		for _, r := range bm.Reviews {
			byID[r.ReviewID] = r
		}
		mrows := bm.Manifest.Reviews
		for i := len(mrows) - 1; i >= 0; i-- {
			mr := mrows[i]
			rev := byID[mr.ReviewID]
			if rev.Status == "landed" || rev.Status == "abandoned" {
				continue
			}
			patch, _ := lastPatch(rev)
			// The commits view is about commit coverage and deliberately does
			// not spend a request per review on signals, so it labels rows
			// with the coarse server status only. Deriving draft/approved here
			// would be claiming counts it never fetched.
			tag := openStateTag(rev.Status)
			rows = append(rows, reviewRow{
				ID: mr.ReviewID, Title: rev.Title, Tag: tag, Patch: patch,
				Ready: readyOf(bm, rev),
			})
		}
	}

	baseName := stackbase.ForManifest(ctx, workdir, "origin", branch, lm)
	baseSHA, _ := shortBaseSHA(ctx, workdir, baseName)
	headSHAOut, _ := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "HEAD").Output()
	headSHA := strings.TrimSpace(string(headSHAOut))

	out := RenderCommits(rd, rows, commits, baseName, baseSHA, headSHA)
	if banner := recoveryBanner(ctx, workdir); banner != "" {
		out = banner + out
	}
	_, err = io.WriteString(w, out)
	return err
}

func recoveryBanner(ctx context.Context, workdir string) string {
	rs, err := repostate.Detect(ctx, repostate.Opts{Workdir: workdir, SkipServer: true})
	if err != nil {
		return ""
	}
	recErr := rs.MustBeClean()
	if recErr == nil {
		return ""
	}
	return "! " + recErr.Error() + "\n"
}

func shortBaseSHA(ctx context.Context, workdir, base string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--short", "origin/"+base).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func lastPatch(r reviewclient.ReviewSummary) (int, string) {
	if n := len(r.Patchsets); n > 0 {
		return r.Patchsets[n-1].Num, r.Patchsets[n-1].Kind
	}
	return 0, ""
}

// dispatchHint is the hint for missing checks in a repo whose lands start
// them. CI runs on the branch head, which is the top review (rows are top
// first), so the hint names it: land the stack when every review can land,
// otherwise start the checks while approvals are outstanding.
func dispatchHint(rows []reviewRow) string {
	top := rows[0].ID
	asOwner := false
	for _, r := range rows {
		switch {
		case r.signalsUnknown(), r.MayLand != nil && !*r.MayLand:
			return "gs checks run " + top
		case r.Tag == "approved":
		case r.Tag == "review" && (r.OwnerLand || r.SoleOwnerFix):
			asOwner = true
		default:
			return "gs checks run " + top
		}
	}
	if asOwner {
		return "gs submit " + top + "  (as owner; starts the checks, then lands)"
	}
	return "gs submit " + top + "  (starts the checks, then lands)"
}

// computeNextHint suggests the next command. checksDispatch: the repo's
// policy has a land start missing required checks itself, so missing checks
// call for a land (or gs checks run), not a push.
func computeNextHint(rows []reviewRow, branchPending, checksDispatch bool) string {
	if branchPending {
		return "gs push"
	}
	// A green higher review is a valid atomic batch boundary for every review
	// below it, even though those lower slice tips are not GitHub branch heads
	// and may have no independent check runs.
	//
	// Submitting a review lands every review below it, so scanning
	// bottom-up stops at the first review the submit could not land: one
	// with an unknown signal (we do not know whether it is landable, and
	// suggesting the submit anyway would be the same confident guess this
	// view must not make), one the caller may not land, and one that is
	// not approved, unless the owner's land is the only one there is (an
	// unmeetable review, or the only owner's change to the policy). The
	// unapproved review's LGTM is then the next step, once no checks
	// stand in the way.
	approve := ""
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.signalsUnknown() || (r.MayLand != nil && !*r.MayLand) {
			break
		}
		checksOK := r.ChecksState != "failure" && r.ChecksState != "pending" && r.ChecksState != "missing"
		if r.Tag == "approved" && checksOK {
			return "gs submit " + r.ID
		}
		// No one else can approve it, so the owner's land is the only one.
		if r.Tag == "review" && r.OwnerLand && checksOK {
			return "gs submit " + r.ID + "  (as owner, lands without the approval)"
		}
		// No other owner can approve the caller's change to the policy.
		if r.Tag == "review" && r.SoleOwnerFix && checksOK {
			return "gs submit " + r.ID + "  (as the only owner, lands without another owner's LGTM)"
		}
		if r.Tag != "approved" && !r.Approved && !r.OwnerLand && !r.SoleOwnerFix {
			approve = r.ApproveHint
			break
		}
	}
	// CI runs on the branch head, so the lower reviews' tips usually report
	// no checks of their own. Their "missing" must not hide a verdict
	// above them: a failure anywhere comes first, then checks still
	// running, and only then checks no one has started.
	if id := lowestWithChecks(rows, "failure"); id != "" {
		return "gs checks " + id + "  (see what failed; fix and push, or gs checks rerun " + id + " if flaky)"
	}
	if lowestWithChecks(rows, "pending") != "" {
		return "wait for checks"
	}
	if lowestWithChecks(rows, "missing") != "" {
		if checksDispatch {
			return dispatchHint(rows)
		}
		return "gs push, then wait for checks"
	}
	return approve
}

// lowestWithChecks is the lowest review in rows (top first) whose checks
// are in state, "" for none.
func lowestWithChecks(rows []reviewRow, state string) string {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].ChecksState == state {
			return rows[i].ID
		}
	}
	return ""
}

// issueHint is the next step for a stack the landing policy refuses until
// it names an issue: name one, unless the caller may land without it (the
// owner bypass), whose land the submit hint then says skips it. A hint
// that is not a land (push first, wait for checks) stands.
func issueHint(hint string, bypass bool) string {
	const name = "gs stack fixes add <ref>  (the landing policy needs a linked issue)"
	if !bypass {
		if hint == "" || strings.HasPrefix(hint, "gs submit ") || strings.HasPrefix(hint, "gs checks run ") {
			return name
		}
		return hint
	}
	if !strings.HasPrefix(hint, "gs submit ") {
		return hint
	}
	f := strings.Fields(hint)
	submit := strings.Join(f[:3], " ")
	rest := strings.TrimSpace(strings.TrimPrefix(hint, submit))
	rest = strings.TrimSuffix(strings.TrimPrefix(rest, "("), ")")
	rest = strings.TrimPrefix(rest, "as owner; ")
	switch rest {
	case "":
		return submit + "  (as owner, lands without a linked issue)"
	case "as owner, lands without the approval":
		return submit + "  (as owner, lands without the approval or a linked issue)"
	}
	return submit + "  (as owner, without a linked issue; " + rest + ")"
}

// fetchLaneCI reads the CI state of a lane's top review. A failed read
// is nil: the row keeps its checks state, as from a server that predates
// CI approval.
func fetchLaneCI(ctx context.Context, c *reviewclient.Client, repo, reviewID string) *reviewclient.ReviewCI {
	ci, err := reviewclient.FetchReviewCI(ctx, c, repo, reviewID)
	if err != nil {
		return nil
	}
	return ci
}

// applyLaneCI records on the top row of a lane where its CI approval
// stands.
func applyLaneCI(row *reviewRow, ci *reviewclient.ReviewCI) {
	if ci == nil || ci.ReviewID != row.ID {
		return
	}
	row.LaneCI = ci.LaneCI()
	row.CIApproval = ci.Capabilities.CIApproval
}

// laneCIHint is the next step on a lane whose top review's CI has not
// run: a maintainer approves it, its contributor waits for one, and once
// approved everyone waits for the checks to report. When the read of the
// lane's CI failed, a lane whose checks are missing still points at
// gs review ci: the server refuses gs checks run on every lane, and a push
// to a lane starts nothing. "" when lane is false and the review says
// nothing about lane CI, when the lane is not waiting on CI, or when the
// branch has a push to make first.
func laneCIHint(rows []reviewRow, lane bool, branchPending bool) string {
	if branchPending || len(rows) == 0 {
		return ""
	}
	if lane && rows[0].LaneCI == reviewclient.LaneCINone && rows[0].ChecksState == "missing" {
		return "gs review ci " + rows[0].ID
	}
	switch rows[0].LaneCI {
	case reviewclient.LaneCINeedsApproval:
		return "gs review ci " + rows[0].ID
	case reviewclient.LaneCIWaiting:
		return "wait for a maintainer to approve CI"
	case reviewclient.LaneCIApproved:
		if rows[0].ChecksState == "missing" {
			return "wait for checks"
		}
	}
	return ""
}

// laneName is a lane as users see it, @handle/branch: the handle of the
// lane owner as the server names them on the lane's reviews, the ULID when
// none of the reviews is theirs yet.
func laneName(t lane.Target, bm *reviewclient.BranchManifest) string {
	who := t.Lane
	if bm != nil {
		for _, r := range bm.Reviews {
			if r.Author.ULID == t.Lane && r.Author.Handle != "" {
				who = r.Author.Handle
			}
		}
	}
	return "@" + who + "/" + t.Branch
}
