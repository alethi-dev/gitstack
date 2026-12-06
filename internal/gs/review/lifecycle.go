package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/redact"
)

// landResponse mirrors the atomic-land wire shape returned by both
// POST /reviews/{id}/land and POST /reviews/land_stack (server source:
// internal/server/httpapi/reviews_land.go).
type landResponse struct {
	Landed      []landedEntry      `json:"landed"`
	NewBaseSHA  string             `json:"new_base_sha"`
	Restacked   []restackedEntry   `json:"restacked"`
	NeedsRebase []needsRebaseEntry `json:"needs_rebase"`
	// BaseBranch is the branch the reviews landed into (servers with stack
	// bases; empty from older ones).
	BaseBranch string `json:"base_branch"`
	// GitHubMirror is the outcome of the mirror push this land triggered.
	// Additive (server ≥ #151); nil from older servers or unmirrored repos.
	GitHubMirror *mirrorPushEntry `json:"github_mirror"`
}

type mirrorPushEntry struct {
	Ref   string `json:"ref"`
	State string `json:"state"` // ok | failed | pending
	SHA   string `json:"sha"`
	Error string `json:"error"`
}

type landedEntry struct {
	ReviewID        string `json:"review_id"`
	LandedCommitSHA string `json:"landed_commit_sha"`
}

type restackedEntry struct {
	ReviewID    string `json:"review_id"`
	NewPatchset int    `json:"new_patchset"`
	NewTip      string `json:"new_tip"`
}

type needsRebaseEntry struct {
	ReviewID         string   `json:"review_id"`
	ConflictingFiles []string `json:"conflicting_files"`
	Onto             string   `json:"onto"`
}

// formatLandResult renders the atomic-land result as human-readable lines:
// landed first (bottom-up order from the server), then restacked, then
// needs-rebase notices.
func formatLandResult(r *render.Renderer, out landResponse) string {
	var b strings.Builder
	base := render.SafeLine(out.BaseBranch)
	if base == "" {
		base = "main" // servers before the stack-base work do not report it
	}
	for _, l := range out.Landed {
		fmt.Fprintf(&b, "%s %s → %s %s\n", r.OK("submitted"), r.ID(render.SafeLine(l.ReviewID)), base, r.Dim(render.SafeLine(l.LandedCommitSHA)))
	}
	for _, e := range out.Restacked {
		fmt.Fprintf(&b, "%s %s → patchset %d\n", r.Dim("restacked"), r.ID(render.SafeLine(e.ReviewID)), e.NewPatchset)
	}
	for _, n := range out.NeedsRebase {
		files := make([]string, len(n.ConflictingFiles))
		for i, f := range n.ConflictingFiles {
			files[i] = render.SafeLine(f)
		}
		fmt.Fprintf(&b, "%s: %s (conflicts: %s)\n", r.Bad("needs rebase"), r.ID(render.SafeLine(n.ReviewID)), strings.Join(files, ", "))
	}
	if m := out.GitHubMirror; m != nil {
		branch := render.SafeLine(strings.TrimPrefix(m.Ref, "refs/heads/"))
		switch m.State {
		case "failed":
			// The land happened, so this stays a warning with exit status 0:
			// a failure would make scripts and agents land again.
			fmt.Fprintf(&b, "%s the land is on GitStack, but GitHub does not have it yet.\n", r.Bad("warning:"))
			fmt.Fprintf(&b, "  The push of %s to GitHub failed: %s\n", branch, render.SafeLine(redact.OneLine(m.Error, 200)))
			fmt.Fprintf(&b, "  Anything that builds or deploys from GitHub's %s has not seen this land.\n", branch)
			fmt.Fprintf(&b, "  next: gs repo resync-github   (retries the push; gs repo mirror-status shows each branch)\n")
			fmt.Fprintf(&b, "  If GitHub refused the push (a protection rule, missing permissions), fix that on GitHub first.\n")
		case "pending":
			fmt.Fprintf(&b, "%s\n", r.Dim("GitHub mirror push still running - gs repo mirror-status shows the outcome"))
		}
	}
	return b.String()
}

func runCreate(ctx context.Context, c *client, opts Options) error {
	// Reject a malformed --fixes up front: silently dropping it (AddFixes
	// skips blanks) would leave the user believing a link exists. Which
	// tracker a reference names is the server's to say, at push.
	for _, ref := range opts.Fixes {
		if !manifest.ValidRef(manifest.NormalizeRef(ref)) {
			return fmt.Errorf("gs review create: --fixes wants an issue reference such as I12 or #12, got %q", ref)
		}
	}
	baseSHA, tipSHA, err := resolveRange(ctx, opts.Range)
	if err != nil {
		return err
	}
	branch, err := currentBranch(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	// Pre-flight: catch the "range base != previous top tip" mistake locally so
	// the user sees a clean error instead of a server-side 4xx after the POST.
	existing, err := loadOrInitManifest(wd, branch)
	if err != nil {
		return err
	}
	if n := len(existing.Reviews); n > 0 {
		prev := existing.Reviews[n-1].TipSHA
		if baseSHA != prev {
			// Two distinct failure modes look identical at this point:
			//  - overlap: the user picked commits already inside an existing
			//    review's slice (baseSHA is reachable from the topmost tip)
			//  - drift: the local manifest is stale (baseSHA points somewhere
			//    the manifest doesn't know about)
			// `git merge-base --is-ancestor baseSHA prev` distinguishes them.
			if overlapID := containingReview(ctx, existing.Reviews, baseSHA); overlapID != "" {
				return repostate.RecoveryErr(
					fmt.Sprintf("gs review create: those commits are already in %s", overlapID),
					fmt.Sprintf("gs review split %s --at <commit>   (to split %s at the boundary you want)", overlapID, overlapID),
				)
			}
			return repostate.RecoveryErr(
				fmt.Sprintf("gs review create: range base %s != previous review tip %s", baseSHA, prev),
				"gs sync   (then re-run gs review create with the correct range)",
			)
		}
	}
	// The stack's base: the manifest's for a stack that has reviews, else
	// the pending base --base or gs worktree add --base recorded. A first
	// review naming the default branch just follows the default.
	firstReview := len(existing.Reviews) == 0
	base := stackbase.Explicit(wd, branch, existing)
	if firstReview && base == trunk.DefaultBranch(ctx, wd, "origin") {
		base = ""
	}
	body := map[string]any{
		"branch":         lane.Key(ctx, branch),
		"title":          opts.Title,
		"merge_kind":     opts.MergeKind,
		"slice_base_sha": baseSHA,
		"slice_tip_sha":  tipSHA,
	}
	if base != "" {
		body["base"] = base
	}
	var out struct {
		ReviewID        string `json:"review_id"`
		PositionInStack int    `json:"position_in_stack"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews", body, &out); err != nil {
		return err
	}
	// Server confirmed — write the manifest. See plan §4: each --create grows
	// the manifest bottom-up so branch_tip stays equal to the topmost review's
	// tip at every intermediate state.
	existing.Reviews = append(existing.Reviews, manifest.ManifestRow{
		ReviewID: out.ReviewID,
		TipSHA:   tipSHA,
	})
	existing.BranchTip = tipSHA
	existing.AddFixes(opts.Fixes)
	if firstReview {
		existing.Base = base
	}
	if err := manifest.Save(wd, existing); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review create: server allocated %s but local manifest write failed: %v", out.ReviewID, err),
			"gs sync",
		)
	}
	if firstReview {
		// The manifest carries the base from here on.
		if err := stackbase.ClearPending(wd, branch); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not clear the pending stack base for %s: %s\n", branch, render.Safe(err.Error()))
		}
	}
	baseNote := ""
	if firstReview && base != "" {
		baseNote = "lands into " + base + "\n"
	}
	fixesNote := ""
	if len(opts.Fixes) > 0 {
		fixesNote = "fixes " + issueRefList(existing.Fixes) + " (closes when the whole stack lands)\n"
	}
	hint := "next: gs push\n"
	if opts.SkipPushHint {
		hint = ""
	}
	// The URL goes alone on its own line, right after the created line, so a
	// tool reading the output (an agent's shell, a GUI) can link the review.
	webURL := reviewclient.ReviewURL(c.cfg.Server, opts.RepoName, out.ReviewID)
	fmt.Fprintf(opts.Stdout, "created %s (position %d)\n%s\n%s%s%s", render.SafeLine(out.ReviewID), out.PositionInStack, render.SafeLine(webURL), baseNote, fixesNote, hint)
	if opts.Created != nil {
		*opts.Created = CreateResult{ReviewID: out.ReviewID, Position: out.PositionInStack, URL: webURL}
	}
	return nil
}

// issueRefList renders issue numbers as "#121, #122".
func issueRefList(refs []string) string {
	return strings.Join(refs, ", ")
}

// mirrorStaleSubmitErr renders a checks_missing refusal that carries the
// server's mirror-divergence evidence (mirror_stale details): GitHub never
// received the branch tip, so waiting for CI cannot succeed and --skip-checks
// would land commits GitHub never built. Returns nil for every other error so
// the callers' existing handling runs.
//
// A refusal can carry a tested boundary alongside mirror_stale (CI passed a
// lower boundary tip, then a server-side move left only the branch tip
// stale). Landing through that boundary is actionable right now and the land
// path re-mirrors the restacked branch, so the boundary hint leads and resync
// stays as the alternative.
func mirrorStaleSubmitErr(err error) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || apiErr.code != "checks_missing" || !apiErr.mirrorStale {
		return nil
	}
	mirrorAt := "nothing for this branch"
	if apiErr.mirrorSHA != "" {
		mirrorAt = shortSHA(apiErr.mirrorSHA)
	}
	next := "next: gs repo resync-github   (pushes what GitHub is missing, then CI can run)"
	if apiErr.testedBoundaryReviewID != "" {
		next = fmt.Sprintf("next: gs submit %s   (CI already passed through this boundary; landing re-mirrors the branch)\n  or: gs repo resync-github   (pushes what GitHub is missing, then CI can run)",
			apiErr.testedBoundaryReviewID)
	}
	failed := ""
	switch {
	case apiErr.mirrorPushErr != "":
		failed = "\nThe last push to GitHub failed: " + redact.OneLine(apiErr.mirrorPushErr, 200)
	case apiErr.mirrorPush == "none":
		failed = "\nNo push to GitHub is queued for it."
	}
	return fmt.Errorf("%w\nThe GitHub mirror is behind: the mirror has %s, the forge has %s.%s\nCI can never report on commits GitHub never received, so do not use --skip-checks.\n%s",
		err, mirrorAt, shortSHA(apiErr.forgeSHA), failed, next)
}

// untestedBoundarySubmitErr renders a checks_missing refusal for a boundary
// CI never ran on: a lower review's tip is not the branch head, so its checks
// never report by themselves. The remedies are landing through an upper
// boundary CI already passed (tested_boundary_review_id), or running CI on
// this review (ci_runnable: the repo mirrors to GitHub) and landing once it
// passes. Returns nil when the refusal offers neither.
func untestedBoundarySubmitErr(err error, reviewID string) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || apiErr.code != "checks_missing" {
		return nil
	}
	ciNext := fmt.Sprintf("gs review ci %s, then gs submit %s once checks pass", reviewID, reviewID)
	if apiErr.ciRequested {
		ciNext = fmt.Sprintf("wait for the CI run on %s to report, then gs submit %s", reviewID, reviewID)
	}
	switch {
	case apiErr.testedBoundaryReviewID != "" && apiErr.ciRunnable:
		return fmt.Errorf("%w\nCI did not test %s; it passed for the combined stack through %s.\nnext: gs submit %s   (land through the tested boundary)\n  or: %s   (land only through %s)",
			err, reviewID, apiErr.testedBoundaryReviewID, apiErr.testedBoundaryReviewID, ciNext, reviewID)
	case apiErr.testedBoundaryReviewID != "":
		return fmt.Errorf("%w\nCI did not test %s; it passed for the combined stack through %s.\nnext: gs submit %s   (land through the tested boundary)\n  or: gs submit --stack   (land the whole tested stack)",
			err, reviewID, apiErr.testedBoundaryReviewID, apiErr.testedBoundaryReviewID)
	case apiErr.ciRequested:
		return fmt.Errorf("%w\nCI was requested for %s and has not reported yet.\nnext: %s", err, reviewID, ciNext)
	case apiErr.ciRunnable:
		return fmt.Errorf("%w\nCI runs by itself only on the top of the stack, so it has not run on %s.\nnext: %s", err, reviewID, ciNext)
	}
	return nil
}

// behindBaseSubmitErr renders a behind_base refusal: a landing review, squash
// or rebase, could not be replayed onto the moved base because of a textual
// conflict. It names the files the server reports and the fix. Returns nil
// for every other error.
func behindBaseSubmitErr(err error) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || apiErr.code != "behind_base" {
		return nil
	}
	files := ""
	if len(apiErr.conflictingFiles) > 0 {
		files = "\nconflicting files: " + strings.Join(apiErr.conflictingFiles, ", ")
	}
	return fmt.Errorf("%w%s\nnext: gs sync   (rebases the stack onto the moved base; resolve, gs add <files>, gs sync --continue), then submit again",
		err, files)
}

// approvalSubmitErr adds the next step to a refusal under the repo's
// approval policy (.gitstack/policy.toml, or its policy.star). The server's message already
// says what is missing ("needs 1 more LGTM from a writer or owner (has 1 of
// 2)", "waiting on requested reviewers: dev2"); this says who can fix it.
// Returns nil for every other error.
func approvalSubmitErr(err error) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	rid := apiErr.reviewID
	if rid == "" {
		rid = "<review>"
	}
	var next string
	switch apiErr.code {
	case "no_lgtm":
		next = fmt.Sprintf("next: ask a writer or owner to run gs review approve %s", rid)
	case "reviewers_pending":
		who := "the requested reviewers"
		if len(apiErr.waitingOn) > 0 {
			who = strings.Join(apiErr.waitingOn, ", ")
		}
		next = fmt.Sprintf("next: ask %s to run gs review approve %s\n  or: gs review reviewers %s --remove <reviewer>   (if they no longer need to review it)", who, rid, rid)
	case "owners_approval_required":
		why := "it changes an owner-controlled .gitstack file"
		if apiErr.ownerLGTMRule != "" {
			why = "the policy.toml rule for " + apiErr.ownerLGTMRule + " asks for one"
		}
		next = fmt.Sprintf("next: ask a repo owner to run gs review approve %s   (%s)", rid, why)
	case "policy_invalid":
		action := "ask a repo owner to land a fix to .gitstack/policy.toml"
		if apiErr.requiredAction != "" {
			action = apiErr.requiredAction
		}
		// A broken policy.toml lets owners land under the defaults; a
		// failing policy.star lets through only the land that fixes it.
		why := "owners can land while it is invalid"
		if strings.Contains(action, ".gitstack/policy.star") {
			why = "nothing else lands until then"
		}
		next = "next: " + action + "   (" + why + ")"
	case "policy_blocked":
		// The message is the policy.star block() or the review's own
		// policy.star failing; the server says what to change.
		action := "change the review so the landing policy no longer blocks it"
		if apiErr.requiredAction != "" {
			action = apiErr.requiredAction
		}
		next = "next: " + action + ", then submit again"
	case "issue_required":
		next = "next: gs stack fixes add <ref>, then submit again   (a repo owner under owners_bypass may land it without one)"
	default:
		return nil
	}
	return fmt.Errorf("%w\n%s", err, next)
}

// noteReadyRaised prints, once per submit, that a refused land request
// still moved the stack's ready line: asking to land a review marks it
// and everything below it ready, so its reviewers hear of it while the
// land waits. A land that goes through needs no note, since the reviews
// it lands leave the stack.
func noteReadyRaised(opts Options, err error, noted *bool) {
	var apiErr *apiResponseError
	if *noted || !errors.As(err, &apiErr) || apiErr.readyRaised == "" {
		return
	}
	*noted = true
	r := render.New(opts.Stdout, opts.Render)
	fmt.Fprintf(opts.Stdout, "%s and the reviews below it are now ready for review\n", r.ID(render.SafeLine(apiErr.readyRaised)))
}

func runSubmit(ctx context.Context, c *client, opts Options) error {
	body := map[string]any{
		"merge_kind":  opts.MergeKind,
		"message":     opts.Message,
		"skip_checks": opts.SkipChecks,
	}
	var out landResponse
	noted := false
	land := func(ctx context.Context) error {
		err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/land", body, &out)
		noteReadyRaised(opts, err, &noted)
		return err
	}
	if err := landWaitingForChecks(ctx, c, opts, land); err != nil {
		if staleErr := mirrorStaleSubmitErr(err); staleErr != nil {
			return staleErr
		}
		if ciErr := untestedBoundarySubmitErr(err, opts.ReviewID); ciErr != nil {
			return ciErr
		}
		if apErr := approvalSubmitErr(err); apErr != nil {
			return apErr
		}
		if bbErr := behindBaseSubmitErr(err); bbErr != nil {
			return bbErr
		}
		return err
	}
	fmt.Fprint(opts.Stdout, formatLandResult(render.New(opts.Stdout, opts.Render), out))
	// Reconciling the local checkout (branch reset, manifest refresh,
	// needs_rebase surfacing) is the caller's responsibility — the `gs review
	// submit` command runs `gs sync` immediately after this returns. We leave
	// the local manifest untouched here so that sync detects the difference.
	return nil
}

func runSubmitStack(ctx context.Context, c *client, opts Options) error {
	branch := opts.Branch
	if branch == "" {
		b, _ := currentBranch(ctx)
		branch = b
	}
	body := map[string]any{
		"branch":      lane.Key(ctx, branch),
		"merge_kind":  opts.MergeKind,
		"skip_checks": opts.SkipChecks,
	}
	var out landResponse
	noted := false
	land := func(ctx context.Context) error {
		err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/land_stack", body, &out)
		noteReadyRaised(opts, err, &noted)
		return err
	}
	if err := landWaitingForChecks(ctx, c, opts, land); err != nil {
		if staleErr := mirrorStaleSubmitErr(err); staleErr != nil {
			return staleErr
		}
		if apErr := approvalSubmitErr(err); apErr != nil {
			return apErr
		}
		if bbErr := behindBaseSubmitErr(err); bbErr != nil {
			return bbErr
		}
		return err
	}
	fmt.Fprint(opts.Stdout, formatLandResult(render.New(opts.Stdout, opts.Render), out))
	// Reconciliation runs via `gs sync` immediately after submit — see
	// runSubmit. Leave the local manifest stale so sync detects the difference.
	return nil
}

func runAbandon(ctx context.Context, c *client, opts Options) error {
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	body := map[string]any{"reason": opts.Reason}
	// The response carries the server's reconciled post-abandon manifest; its
	// branch_tip is the tip the server actually moved the branch ref to (or
	// left it at). The local-branch reset below is gated on it, so a stale
	// local manifest can never make the client reset for a server-side move
	// that did not happen.
	var resp struct {
		Manifest *manifest.Manifest `json:"manifest"`
	}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/abandon", body, &resp); err != nil {
		return err
	}
	if resp.Manifest != nil {
		if verr := resp.Manifest.Validate(); verr != nil {
			// The abandon is done; with no manifest to trust, the local
			// reset below is skipped and gs sync reconciles.
			fmt.Fprintf(os.Stderr, "warning: the server sent an invalid stack manifest after the abandon (%v); run gs sync\n", verr)
			resp.Manifest = nil
		}
	}
	m, err := manifest.Load(wd)
	if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review abandon: server abandoned but local manifest unreadable: %v", err),
			"gs sync",
		)
	}
	if m == nil || !slices.ContainsFunc(m.Reviews, func(r manifest.ManifestRow) bool { return r.ReviewID == opts.ReviewID }) {
		// The review has no row in this checkout's stack: a stray left over
		// from an earlier stack (issue #301), or a review on another branch.
		// The server abandon is the whole job; there is no local row to drop.
		fmt.Fprintf(opts.Stdout, "abandoned %s\n", opts.ReviewID)
		return nil
	}
	oldTip := m.BranchTip
	wasTop := len(m.Reviews) > 0 && m.Reviews[len(m.Reviews)-1].ReviewID == opts.ReviewID
	if err := applyAbandonMutation(m, opts.ReviewID); err != nil {
		return fmt.Errorf("gs review abandon: %w", err)
	}
	if err := manifest.Save(wd, m); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review abandon: manifest write failed: %v", err),
			"gs sync",
		)
	}
	fmt.Fprintf(opts.Stdout, "abandoned %s\n", opts.ReviewID)
	// The server's post-abandon manifest is what it holds now: record it as
	// this checkout's view of the server (the manifest mirror ref), as a
	// push or sync does. Left at the pre-abandon manifest, the mirror no
	// longer matched the local file, so the slot read as an unpushed stack
	// and every write on another branch refused ("the manifest slot holds
	// an unpushed stack"). A local file with unpushed rows of its own still
	// differs from it, and stays protected.
	if resp.Manifest != nil && resp.Manifest.Branch == m.Branch {
		if blob, err := manifest.MarshalPersistent(resp.Manifest); err == nil {
			_ = repostate.UpdateManifestMirrorRef(ctx, wd, m.Branch, blob)
		}
	}
	// The abandoned review was the top of the stack: the server moved
	// refs/heads/<branch> down to the new branch_tip (issue #242), so the
	// local branch must follow or the next push is rejected on the tip
	// mismatch. Reset only when it is unambiguous — HEAD attached on the
	// branch, sitting exactly at the pre-abandon tip, clean tree; anything
	// else routes through gs sync, which owns the guarded reconcile.
	serverConfirms := resp.Manifest != nil && resp.Manifest.BranchTip == m.BranchTip
	if wasTop && m.BranchTip != "" && m.BranchTip != oldTip {
		if serverConfirms {
			// The server moved refs/heads/<branch>; mirror the confirmed move
			// into the remote-tracking ref too, whether or not the local-branch
			// reset below fires. gs push arms --force-with-lease off
			// refs/remotes/origin/<branch>, so a tracking ref left at the
			// abandoned tip arms every later lease with a value the server no
			// longer holds, wedging the branch in a push/sync loop (issue #250).
			updateRemoteTrackingRef(ctx, wd, m.Branch, m.BranchTip)
		}
		if serverConfirms && abandonResetLocalBranch(ctx, wd, m.Branch, oldTip, m.BranchTip) {
			short := m.BranchTip
			if len(short) >= 12 {
				short = short[:12]
			}
			fmt.Fprintf(opts.Stdout, "reset %s to %s\n", m.Branch, short)
		} else {
			fmt.Fprintf(opts.Stdout, "next: gs sync   (the branch tip moved down; sync reconciles your checkout)\n")
		}
	}
	return nil
}

// updateRemoteTrackingRef force-updates refs/remotes/origin/<branch> to the
// server-confirmed tip. Best-effort: the tip is normally already a local
// object (the pre-abandon history contains it), and a failed update merely
// leaves the ref as stale as it was.
func updateRemoteTrackingRef(ctx context.Context, wd, branch, tip string) {
	if branch == "" || tip == "" {
		return
	}
	_ = exec.CommandContext(ctx, "git", "-C", wd, "update-ref", "--end-of-options", lane.For(ctx, wd, branch).Tracking("origin"), tip).Run()
}

// abandonResetLocalBranch moves the local branch down to newTip after an
// abandon-of-top, mirroring the server-side ref move. Returns false (and
// touches nothing) unless HEAD is attached on branch at exactly oldTip with a
// clean tracked tree — the caller then defers to gs sync.
func abandonResetLocalBranch(ctx context.Context, wd, branch, oldTip, newTip string) bool {
	if branch == "" || oldTip == "" {
		return false
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(out)) != branch {
		return false
	}
	head, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(head)) != oldTip {
		return false
	}
	st, err := exec.CommandContext(ctx, "git", "-C", wd, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil || len(strings.TrimSpace(string(st))) > 0 {
		return false
	}
	return exec.CommandContext(ctx, "git", "-C", wd, "reset", "--hard", "--end-of-options", newTip).Run() == nil
}

func runRebase(ctx context.Context, c *client, opts Options) error {
	wd, err := workdir(opts)
	if err != nil {
		return err
	}
	if opts.Stack {
		return runRebaseStack(ctx, c, opts, wd)
	}
	branch, err := currentBranch(ctx)
	if err != nil {
		return err
	}
	// A branch --onto other than the stack's base would move one review off
	// the base its stack lands into. The base belongs to the whole stack.
	if ontoBranch(opts.Onto) != "" {
		if cur := stackbase.Resolve(ctx, wd, "origin", branch); ontoBranch(opts.Onto) != cur {
			return repostate.RecoveryErr(
				fmt.Sprintf("gs review rebase: %s lands into %s; the base belongs to the whole stack", branch, cur),
				fmt.Sprintf("gs review rebase --stack --onto %s   (moves every review onto %s)", ontoBranch(opts.Onto), ontoBranch(opts.Onto)))
		}
	}
	if err := publishUnpushedStackEdit(ctx, c, wd, opts.RepoName, branch, opts.Stdout); err != nil {
		return err
	}
	body := map[string]any{"onto": opts.Onto}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/rebase", body, nil); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "rebased %s\n", opts.ReviewID)
	if err := syncManifestFromServer(ctx, c, wd, opts.RepoName, branch); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review rebase: %s rebased but manifest sync failed: %v", opts.ReviewID, err),
			"gs sync",
		)
	}
	return nil
}

// runRebaseStack fans out a per-review rebase across every entry in the
// branch's local manifest, bottom-up. The first per-review failure stops
// the loop and reports stopped_at; the manifest is synced from the server
// regardless so the user can see which rebases landed.
func runRebaseStack(ctx context.Context, c *client, opts Options, wd string) error {
	branch := opts.Branch
	if branch == "" {
		b, err := currentBranch(ctx)
		if err != nil {
			return err
		}
		branch = b
	}
	if err := publishUnpushedStackEdit(ctx, c, wd, opts.RepoName, branch, opts.Stdout); err != nil {
		return err
	}
	m, err := loadOrInitManifest(wd, branch)
	if err != nil {
		return fmt.Errorf("gs review rebase --stack: %w", err)
	}
	if m == nil || len(m.Reviews) == 0 {
		fmt.Fprintf(opts.Stdout, "no reviews on branch %s\n", branch)
		return nil
	}
	// --onto <branch> moves the stack to that base: the bottom review's
	// rebase also records it as the base of every review in the stack. A
	// commit id only rebases; the base stays.
	retarget := ontoBranch(opts.Onto)
	var firstErr error
	var stoppedAt string
	confirmed := false
	for i, row := range m.Reviews {
		body := map[string]any{"onto": opts.Onto}
		if i == 0 && retarget != "" {
			body["retarget"] = true
		}
		var resp struct {
			BaseBranch string `json:"base_branch"`
		}
		if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+row.ReviewID+"/rebase", body, &resp); err != nil {
			firstErr = err
			stoppedAt = row.ReviewID
			break
		}
		fmt.Fprintf(opts.Stdout, "rebased %s\n", row.ReviewID)
		if i == 0 && retarget != "" && resp.BaseBranch == retarget {
			confirmed = true
		}
	}
	syncErr := syncManifestFromServer(ctx, c, wd, opts.RepoName, branch)
	if syncErr != nil && firstErr == nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("gs review rebase --stack: manifest sync failed: %v", syncErr),
			"gs sync",
		)
	}
	if retarget != "" {
		// A conflicting bottom rebase still records the new base; the synced
		// manifest says whether it did.
		if !confirmed && syncErr == nil && stoppedAt == m.Reviews[0].ReviewID {
			if synced, err := manifest.LoadForBranch(wd, branch); err == nil && synced.Base == retarget {
				confirmed = true
			}
		}
		var apiErr *apiResponseError
		bottomConflicted := stoppedAt == m.Reviews[0].ReviewID && errors.As(firstErr, &apiErr) && apiErr.code == "needs_rebase"
		switch {
		case confirmed:
			fmt.Fprintf(opts.Stdout, "stack now lands into %s\n", retarget)
		case stoppedAt != m.Reviews[0].ReviewID || bottomConflicted:
			fmt.Fprintf(opts.Stdout, "the server did not record %s as the stack's base; the stack still lands into %s\n",
				retarget, stackbase.Resolve(ctx, wd, "origin", branch))
		}
	}
	if firstErr != nil {
		fmt.Fprintf(opts.Stdout, "stopped at %s\n", stoppedAt)
		return fmt.Errorf("gs review rebase --stack: %s: %w", stoppedAt, firstErr)
	}
	return nil
}

// ontoBranch returns the branch a --onto value names, or "" for an empty
// value or a full commit id (which rebases without moving the stack's base).
func ontoBranch(onto string) string {
	if onto == "" || fullSHARe.MatchString(onto) {
		return ""
	}
	return strings.TrimPrefix(onto, "refs/heads/")
}

var fullSHARe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// containingReview returns the ID of the review whose slice contains sha, or
// "" if sha isn't in any review's slice. A commit X is in review R's slice iff
// X is an ancestor of R.TipSHA but not an ancestor of the previous review's
// tip (with `is-ancestor` returning true for X==tip).
func containingReview(ctx context.Context, reviews []manifest.ManifestRow, sha string) string {
	isAnc := func(a, b string) bool {
		if a == "" || b == "" {
			return false
		}
		return exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", "--end-of-options", a, b).Run() == nil
	}
	prevTip := ""
	for _, r := range reviews {
		if isAnc(sha, r.TipSHA) {
			if prevTip == "" || !isAnc(sha, prevTip) || sha == r.TipSHA {
				return r.ReviewID
			}
		}
		prevTip = r.TipSHA
	}
	return ""
}

// resolveRange resolves a `git rev-range` expression like `HEAD~3..HEAD~1`
// into (baseSHA, tipSHA). Empty range means whole branch.
func resolveRange(ctx context.Context, rng string) (string, string, error) {
	if rng == "" {
		tip, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
		if err != nil {
			return "", "", err
		}
		return "", strings.TrimSpace(string(tip)), nil
	}
	parts := strings.SplitN(rng, "..", 2)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid range %q (want a..b)", rng)
	}
	baseOut, err := exec.CommandContext(ctx, "git", "rev-parse", parts[0]).Output()
	if err != nil {
		return "", "", err
	}
	tipOut, err := exec.CommandContext(ctx, "git", "rev-parse", parts[1]).Output()
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(string(baseOut)), strings.TrimSpace(string(tipOut)), nil
}
