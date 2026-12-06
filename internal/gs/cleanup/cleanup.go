// Package cleanup implements `gs cleanup`, the post-land branch cleanup path.
package cleanup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/syncop"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type Options struct {
	Workdir string
	Repo    string
	Config  *config.Config
	Remote  string
	// Branch optionally names the branch to clean. Empty means the current
	// branch (the classic flow). A named branch is cleaned from anywhere —
	// HEAD and the working tree are never touched — including when only the
	// remote branch is left.
	Branch     string
	BaseBranch string
	// DryRun answers "would cleanup delete this branch?" without deleting
	// anything — the authoritative landed-state query for external tools
	// (exit 0 iff every review is landed/abandoned and the branch's content
	// is on the base). Generic ancestry checks (`git branch --merged`)
	// report false negatives after a squash-land; this doesn't.
	// The printed verdict predicts what the real run would delete:
	// it evaluates the same remote-deletion gate (remoteDeletionVerdict /
	// forceableReviewGate), so a remote the real cleanup would keep — e.g.
	// "server did not report closed reviews" — is reported as kept, not
	// folded into a blanket "would delete it".
	DryRun       bool
	KeepRemote   bool
	DeleteRemote bool
	// ForceBase reconciles a diverged base branch (reset to origin) even when
	// gs cannot verify the base's unique commits are already landed. Without
	// it, cleanup refuses an unsafe reset and prints a gs-native recovery hint.
	ForceBase bool
	// DiscardUnlanded force-deletes a named LOCAL junk branch whose content gs
	// considers unlanded (the squash-aware content check fails) — a stray branch
	// from the old checkout fall-through, or an abandoned experiment never carved
	// into reviews. It bypasses ONLY that content check: the server open-review
	// gate and the checked-out-in-worktree gate still refuse. It prints the
	// commits it discards first, and never touches the remote (the server may
	// still hold the content as patchset refs). Refused by default so the safe
	// path stays the default. Requires a branch name you are not standing on.
	DiscardUnlanded bool
	// Force deletes the REMOTE branch even when the server reports zero
	// reviews for it (the "server did not report closed reviews" refusal) —
	// the case a GitHub-PR-mirrored branch hits once its mirror review is
	// abandoned in favor of a separately-carved stack that lands the same
	// content under a different branch name, with nothing left recording
	// that this branch's work is done. It does NOT bypass a genuinely open
	// review (the server explicitly reporting a non-terminal status), the
	// worktree-checked-out gate, or a failed/unreachable server check —
	// those stay hard refusals; Force only covers "the server answered and
	// said nothing," which is the one case where a human can know more than
	// gs can verify. Prints a note explaining the override before deleting.
	Force bool
	Out   io.Writer
	// Render carries the resolved output flags (--plain/--no-color/...) so
	// the colored outcome verbs honor them. The zero value means "decide from
	// the writer" (color iff Out is a TTY), so callers that don't set it keep
	// the old behavior.
	Render render.Options
}

type syncFunc func(context.Context, *config.Config, string, string, io.Writer) error

// reviewsFunc fetches the server's review summaries for a branch. Injected
// so tests can stub the server's verdict.
type reviewsFunc func(ctx context.Context, cfg *config.Config, repoName, branch string) ([]reviewclient.ReviewSummary, error)

func Run(ctx context.Context, opts Options) error {
	// Cleanup reconciles a landed branch; keep sync to the manifest-only
	// (non-rewriting) path so it never triggers a base rebase mid-cleanup.
	syncManifestOnly := func(c context.Context, cfg *config.Config, repo, wd string, w io.Writer) error {
		return syncop.Run(c, cfg, repo, wd, w, syncop.Opts{ManifestOnly: true})
	}
	return run(ctx, opts, syncManifestOnly, fetchBranchReviews)
}

func run(ctx context.Context, opts Options, sync syncFunc, fetchReviews reviewsFunc) error {
	wd := opts.Workdir
	if wd == "" {
		var err error
		wd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	// The painter renders cleanup's outcome verbs (deleted/kept/reconciled/
	// fully landed): opts.Render carries the resolved --plain/--no-color flags,
	// and its zero value falls back to TTY detection on out (so piped output
	// and tests stay uncolored).
	p := render.New(out, opts.Render)
	remote := opts.Remote
	if remote == "" {
		remote = "origin"
	}
	if opts.DryRun && opts.DiscardUnlanded {
		return fmt.Errorf("--dry-run and --discard-unlanded are mutually exclusive")
	}
	current, herr := headBranch(ctx, wd)
	if opts.DiscardUnlanded {
		// The escape targets a named junk branch you are NOT on: it force-
		// deletes the local ref, so HEAD must be elsewhere. runByName holds the
		// content check --discard-unlanded relaxes (and the gates it keeps).
		if opts.Branch == "" {
			return fmt.Errorf("--discard-unlanded needs a branch name: gs cleanup <branch> --discard-unlanded")
		}
		if herr == nil && opts.Branch == current {
			return fmt.Errorf("cannot discard %s while it is checked out; switch to the base branch first, then: gs cleanup %s --discard-unlanded", opts.Branch, opts.Branch)
		}
		return runByName(ctx, opts, wd, out, remote, fetchReviews)
	}
	if opts.DryRun {
		branch := opts.Branch
		if branch == "" {
			if herr != nil {
				return fmt.Errorf("cleanup --dry-run requires an attached branch (or a branch name)")
			}
			branch = current
		}
		return dryRun(ctx, opts, wd, out, remote, branch, fetchReviews)
	}
	if opts.Branch != "" && opts.Branch != current {
		return runByName(ctx, opts, wd, out, remote, fetchReviews)
	}
	branch := current
	if herr != nil {
		return fmt.Errorf("cleanup requires an attached branch (or a branch name: gs cleanup <branch>)")
	}
	if err := ensureClean(ctx, wd); err != nil {
		return err
	}
	if sync != nil {
		if err := sync(ctx, opts.Config, opts.Repo, wd, out); err != nil {
			return fmt.Errorf("sync: %w", err)
		}
	}
	if m, err := manifest.LoadForBranch(wd, branch); err == nil && len(m.Reviews) > 0 {
		// A refusal that deleted nothing, so it must not exit 0 (#299). Being
		// on the base branch, below, is the genuine nothing-to-do case.
		return fmt.Errorf("branch %s still has %d review(s); cleanup left it checked out and deleted nothing\nnext: gs stack   (land or abandon them, then rerun gs cleanup)", branch, len(m.Reviews))
	} else if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return err
	}
	base := opts.BaseBranch
	if base == "" {
		base = trunk.DefaultBranch(ctx, wd, remote)
	}
	if base == "" {
		base = "main"
	}
	if branch == base {
		_, _ = fmt.Fprintf(out, "on %s; no branch to delete\n", base)
		return nil
	}
	if err := trunk.Fetch(ctx, wd, remote, base); err != nil {
		return fmt.Errorf("fetch %s/%s: %w", remote, base, err)
	}
	baseRef := "refs/remotes/" + remote + "/" + base
	if !trunk.RefExists(ctx, wd, baseRef) {
		baseRef = "refs/heads/" + base
	}
	if !trunk.RefExists(ctx, wd, baseRef) {
		return fmt.Errorf("base branch %s not found locally or on %s", base, remote)
	}
	// Judge landed work by content, not exact tree equality. The base may have
	// moved on after this branch was squash-landed; requiring equal trees would
	// then refuse the checked-out cleanup path even though named cleanup safely
	// deletes the same branch. ChangesLanded is conservative on git errors and
	// on content it cannot prove is upstream. The content is judged against
	// the branch the stack landed into, which is not always the one cleanup
	// returns to, and only above the stack's fork point: commits the branch
	// shares with origin/<trunk> are not the stack's (see
	// trunk.StackChangesLanded).
	var landedReviews []reviewclient.ReviewSummary
	if opts.Config != nil && fetchReviews != nil {
		landedReviews, _ = fetchReviews(ctx, opts.Config, opts.Repo, branch)
	}
	carves := unpushedCarves(ctx, opts, landedReviews)
	landedReviews = withoutCarves(landedReviews, carves)
	contentRef, err := contentBaseRef(ctx, wd, remote, base, baseRef, contentBase(wd, branch, base, landedReviews))
	if err != nil {
		return err
	}
	if !trunk.StackChangesLanded(ctx, wd, branch, contentRef, stackbase.ForkRefs(ctx, wd, remote, branch)...) {
		return fmt.Errorf("branch %s has no open reviews, but carries commits whose content is not on %s; not deleting", branch, shortRef(contentRef))
	}
	deleteRemote := opts.DeleteRemote
	if !deleteRemote && !opts.KeepRemote {
		var reason string
		deleteRemote, reason = shouldDeleteRemoteBranch(ctx, opts, wd, remote, branch, fetchReviews, carves)
		if reason != "" && !remoteBranchPresent(ctx, wd, remote, branch) {
			// Never pushed, or already gone: there is no remote branch to
			// keep or force-delete, so say nothing about one.
			deleteRemote, reason = false, ""
		}
		if reason != "" {
			if deleteRemote {
				_, _ = fmt.Fprintf(out, "%s remote branch %s/%s (%s; forced)\n", p.Warn("note: deleting"), remote, branch, reason)
			} else {
				_, _ = fmt.Fprintf(out, "%s remote branch %s/%s (%s)\n", p.Warn("kept"), remote, branch, reason)
			}
		}
	}
	// Inside a linked worktree the base branch is usually checked out in
	// another worktree, and `git checkout <base>` would die with "already
	// checked out at ...". Detach at the base tip instead — that still moves
	// HEAD off the branch so it can be deleted — and say where the base lives.
	if otherWT := branchWorktree(ctx, wd, base); otherWT != "" && !samePath(otherWT, repoToplevel(ctx, wd)) {
		if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "checkout", "-q", "--detach", baseRef).CombinedOutput(); err != nil {
			return fmt.Errorf("detach at %s: %w\n%s", shortRef(baseRef), err, cout)
		}
		_, _ = fmt.Fprintf(out, "base branch %s is checked out at %s; left this worktree detached at %s\n", base, otherWT, shortRef(baseRef))
	} else if err := checkoutBase(ctx, wd, base, baseRef, opts.ForceBase, out, p); err != nil {
		return err
	}
	if err := manifest.ClearLastBranch(wd); err != nil {
		return err
	}
	// Abandon only once nothing else can refuse: the deletions follow.
	if err := abandonCarves(ctx, opts, out, p, carves); err != nil {
		return err
	}
	if deleteRemote {
		deleted, err := deleteRemoteBranch(ctx, wd, remote, branch)
		if err != nil {
			return fmt.Errorf("delete remote branch %s/%s: %w", remote, branch, err)
		}
		if deleted {
			_, _ = fmt.Fprintf(out, "%s remote branch %s/%s\n", p.OK("deleted"), remote, branch)
		}
	}
	if err := deleteLocalBranch(ctx, wd, branch); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s local branch %s; now on %s\n", p.OK("deleted"), branch, base)
	// The branch is gone; drop its pending-force entry too. The post-land
	// reconcile records pending-force, but after a land there is no next push
	// to drain it, and a stale entry would grant a future branch reusing the
	// name an unearned force-with-lease. Printed first so a sidecar failure
	// can't hide the deletion that already happened. A pending stack base
	// (gs worktree add --base) goes too, for the same reason.
	if err := stackbase.ClearPending(wd, branch); err != nil {
		_, _ = fmt.Fprintf(out, "%s could not clear the pending stack base for %s: %s\n", p.Warn("warning:"), branch, render.Safe(err.Error()))
	}
	return manifest.RemovePendingForce(wd, branch)
}

// dryRun evaluates the deletion verdict without mutating anything: open
// reviews fail, unlanded content fails, otherwise the branch is fully landed
// and the command exits 0. HEAD and the working tree are never touched, so
// it works from anywhere — including on the current branch.
func dryRun(ctx context.Context, opts Options, wd string, out io.Writer, remote, branch string, fetchReviews reviewsFunc) error {
	base := opts.BaseBranch
	if base == "" {
		base = trunk.DefaultBranch(ctx, wd, remote)
	}
	if base == "" {
		base = "main"
	}
	if branch == base {
		return fmt.Errorf("%s is the base branch, not a review branch", base)
	}
	if err := trunk.Fetch(ctx, wd, remote, base); err != nil {
		return fmt.Errorf("fetch %s/%s: %w", remote, base, err)
	}
	baseRef := "refs/remotes/" + remote + "/" + base
	if !trunk.RefExists(ctx, wd, baseRef) {
		baseRef = "refs/heads/" + base
	}
	if !trunk.RefExists(ctx, wd, baseRef) {
		return fmt.Errorf("base branch %s not found locally or on %s", base, remote)
	}

	var reviews []reviewclient.ReviewSummary
	serverChecked := false
	if opts.Config != nil && fetchReviews != nil {
		if rs, err := fetchReviews(ctx, opts.Config, opts.Repo, branch); err == nil {
			reviews = rs
			serverChecked = true
		}
	}
	carves := unpushedCarves(ctx, opts, reviews)
	if r := blockingReview(reviews, carves); r != "" {
		return fmt.Errorf("branch %s still has an open review (%s)\n%s", branch, r, openReviewNext(r))
	}
	reviews = withoutCarves(reviews, carves)

	localExists := trunk.RefExists(ctx, wd, "refs/heads/"+branch)
	contentRef := baseRef
	if localExists {
		var err error
		if contentRef, err = contentBaseRef(ctx, wd, remote, base, baseRef, contentBase(wd, branch, base, reviews)); err != nil {
			return err
		}
	}
	if localExists && !trunk.StackChangesLanded(ctx, wd, branch, contentRef, stackbase.ForkRefs(ctx, wd, remote, branch)...) {
		return fmt.Errorf("branch %s carries commits whose content is not on %s", branch, shortRef(contentRef))
	}
	if !localExists {
		// No local ref means there is nothing to content-check (ChangesLanded
		// needs a local commit to diff): the review list is the only evidence
		// of landing. Mirror the same invariant the real deletion path enforces
		// (shouldDeleteRemoteBranch / remoteDeletionVerdict below) — zero
		// reviews reported is inconclusive, not proof of landing. A branch
		// whose work landed under a different branch name (e.g. a
		// GitHub-mirrored PR carved under a synthetic gh-pr/<n> label) reports
		// no reviews of its own even though it's long gone; without this check
		// dry-run would wrongly call it "fully landed".
		if !serverChecked {
			return fmt.Errorf("no local branch %s and the server check is unavailable; cannot verify", branch)
		}
		if len(reviews) == 0 && !opts.Force {
			return fmt.Errorf("no local branch %s and the server reported no reviews for it; cannot verify it's landed (use --force to delete anyway)", branch)
		}
	}
	if !serverChecked {
		_, _ = fmt.Fprintf(out, "note: server check unavailable; verdict is content-only\n")
	}

	// The branch is landed (exit 0 from here on). Predict what the real run
	// would actually delete by evaluating the SAME remote-deletion gate it
	// uses (remoteDeletionVerdict, shared with runByName; run's
	// shouldDeleteRemoteBranch applies the identical checks). Without this,
	// dry-run said "cleanup would delete it" for a branch whose remote the
	// real cleanup then keeps ("server did not report closed reviews") —
	// breaking dry-run's contract as the authoritative prediction (#154).
	deleteRemote := opts.DeleteRemote
	remoteReason := ""
	switch {
	case deleteRemote:
	case opts.KeepRemote:
		remoteReason = "--keep-remote"
	default:
		deleteRemote, remoteReason = remoteDeletionVerdict(ctx, opts, wd, remote, branch, reviews, serverChecked)
	}
	if remoteReason != "" && !remoteBranchPresent(ctx, wd, remote, branch) {
		// No remote branch to keep (or force-delete): predict only what the
		// real run touches, as it says nothing about a remote it lacks.
		deleteRemote, remoteReason = false, ""
	}

	p := render.New(out, opts.Render)
	for _, id := range carves {
		_, _ = fmt.Fprintf(out, "%s %s (%s)\n", p.Warn("would abandon"), id, carveWhy)
	}
	landed := fmt.Sprintf("branch %s is %s", branch, p.OK("fully landed"))
	switch {
	case !deleteRemote && remoteReason == "" && localExists:
		_, _ = fmt.Fprintf(out, "%s; cleanup would delete the local branch\n", landed)
	case !deleteRemote && remoteReason == "":
		_, _ = fmt.Fprintf(out, "%s; cleanup would delete nothing: no local branch and no remote branch\n", landed)
	case deleteRemote:
		if remoteReason != "" {
			// Mirror the real run's forced-deletion note (--force past the
			// zero-review gate) so the prediction reads like the outcome.
			_, _ = fmt.Fprintf(out, "%s remote branch %s/%s (%s; forced)\n", p.Warn("note: would delete"), remote, branch, remoteReason)
		}
		_, _ = fmt.Fprintf(out, "%s; cleanup would delete it\n", landed)
	case localExists:
		_, _ = fmt.Fprintf(out, "%s; cleanup would delete the local branch but keep the remote branch %s/%s (%s)\n", landed, remote, branch, remoteReason)
	default:
		_, _ = fmt.Fprintf(out, "%s, but cleanup would delete nothing: no local branch, and the remote branch %s/%s would be kept (%s)\n", landed, remote, branch, remoteReason)
	}
	return nil
}

// runByName cleans up a branch other than the current one. It never moves
// HEAD or touches the working tree, so it works from anywhere — including
// when only the remote branch is left after the local one was deleted.
func runByName(ctx context.Context, opts Options, wd string, out io.Writer, remote string, fetchReviews reviewsFunc) error {
	p := render.New(out, opts.Render)
	branch := opts.Branch
	base := opts.BaseBranch
	if base == "" {
		base = trunk.DefaultBranch(ctx, wd, remote)
	}
	if base == "" {
		base = "main"
	}
	if branch == base {
		return fmt.Errorf("refusing to clean up the base branch %s", base)
	}
	if err := trunk.Fetch(ctx, wd, remote, base); err != nil {
		return fmt.Errorf("fetch %s/%s: %w", remote, base, err)
	}
	baseRef := "refs/remotes/" + remote + "/" + base
	if !trunk.RefExists(ctx, wd, baseRef) {
		baseRef = "refs/heads/" + base
	}
	if !trunk.RefExists(ctx, wd, baseRef) {
		return fmt.Errorf("base branch %s not found locally or on %s", base, remote)
	}

	// The server is the authority on review state — the local manifest slot
	// belongs to the current branch, not this one.
	var reviews []reviewclient.ReviewSummary
	serverChecked := false
	if opts.Config != nil && fetchReviews != nil {
		if rs, err := fetchReviews(ctx, opts.Config, opts.Repo, branch); err == nil {
			reviews = rs
			serverChecked = true
		}
	}
	carves := unpushedCarves(ctx, opts, reviews)
	if r := blockingReview(reviews, carves); r != "" {
		return fmt.Errorf("branch %s still has an open review (%s) on the server; not deleting\n%s", branch, r, openReviewNext(r))
	}
	reviews = withoutCarves(reviews, carves)
	localExists := trunk.RefExists(ctx, wd, "refs/heads/"+branch)
	if localExists {
		if wt := branchWorktree(ctx, wd, branch); wt != "" {
			return fmt.Errorf("branch %s is checked out at %s; not deleting\nnext: gs cleanup   (from that worktree, or remove the worktree first)", branch, wt)
		}
		// Content-based safety: squash-landing rewrites SHAs, so ancestry
		// checks like `git branch --merged` report false negatives. What
		// matters is whether the branch's content is already upstream, on
		// the branch its stack landed into.
		contentRef, err := contentBaseRef(ctx, wd, remote, base, baseRef, contentBase(wd, branch, base, reviews))
		if err != nil {
			return err
		}
		if !trunk.StackChangesLanded(ctx, wd, branch, contentRef, stackbase.ForkRefs(ctx, wd, remote, branch)...) {
			if !opts.DiscardUnlanded {
				return fmt.Errorf("branch %s carries commits whose content is not on %s; not deleting", branch, shortRef(contentRef))
			}
			// --discard-unlanded bypasses the content check, leaving the
			// open-review loop above as the only server-side gate. When the
			// server was configured but the fetch failed that gate could not
			// run, so say so — here, where the discard actually proceeds,
			// rather than before the worktree gate where the note could
			// precede a refusal or a plain landed delete.
			if opts.Config != nil && !serverChecked {
				_, _ = fmt.Fprintf(out, "note: could not verify open reviews on the server; discarding %s on your explicit request\n", branch)
			}
			// Explicit consent: the branch is junk. Print exactly what will be
			// lost, then fall through to delete the LOCAL branch only.
			printDiscarded(ctx, wd, out, branch, baseRef)
		}
	}

	deleteRemote := opts.DeleteRemote
	switch {
	case opts.DiscardUnlanded:
		// --discard-unlanded deletes the local branch only; the remote may still
		// hold this content as patchset refs, so never delete it here.
		deleteRemote = false
	case !deleteRemote && !opts.KeepRemote:
		var reason string
		deleteRemote, reason = remoteDeletionVerdict(ctx, opts, wd, remote, branch, reviews, serverChecked)
		if reason != "" && !remoteBranchPresent(ctx, wd, remote, branch) {
			// Never pushed, or already gone: there is no remote branch to
			// keep or force-delete, so say nothing about one.
			deleteRemote, reason = false, ""
		}
		switch {
		case reason == "":
		case deleteRemote:
			_, _ = fmt.Fprintf(out, "%s remote branch %s/%s (%s; forced)\n", p.Warn("note: deleting"), remote, branch, reason)
		case !localExists:
			// The gate kept the only copy of the branch, so this run would
			// delete nothing. That is a refusal, not a no-op: fail like
			// --dry-run does rather than exiting 0 on "nothing to delete".
			// The pending-force entry stays, as on every other refusal.
			return keptRemoteRefusal(remote, branch, reason)
		default:
			// Partial outcome: the local branch is deleted below, so the run
			// did something and exits 0, but the kept remote is reported.
			_, _ = fmt.Fprintf(out, "%s remote branch %s/%s (%s)\n", p.Warn("kept"), remote, branch, reason)
		}
		// A branch on neither side leaves reason empty: the gate had nothing
		// to keep, and "nothing to delete" below is the truth.
	}

	if err := abandonCarves(ctx, opts, out, p, carves); err != nil {
		return err
	}
	deletedAny := false
	if deleteRemote {
		deleted, err := deleteRemoteBranch(ctx, wd, remote, branch)
		if err != nil {
			return fmt.Errorf("delete remote branch %s/%s: %w", remote, branch, err)
		}
		if deleted {
			_, _ = fmt.Fprintf(out, "%s remote branch %s/%s\n", p.OK("deleted"), remote, branch)
			deletedAny = true
		}
	}
	if localExists {
		if err := deleteLocalBranch(ctx, wd, branch); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "%s local branch %s\n", p.OK("deleted"), branch)
		deletedAny = true
	}
	if !deletedAny {
		_, _ = fmt.Fprintf(out, "%s for branch %s\n", p.Dim("nothing to delete"), branch)
	}
	// The branch is gone now — deleted because its content landed, or discarded
	// on explicit --discard-unlanded consent, or already absent. Drop its
	// pending-force entry: nothing will push it again, and a stale entry would
	// grant a future branch reusing the name an unearned force-with-lease.
	return manifest.RemovePendingForce(wd, branch)
}

func shouldDeleteRemoteBranch(ctx context.Context, opts Options, wd, remote, branch string, fetchReviews reviewsFunc, carves []string) (bool, string) {
	if fetchReviews == nil || opts.Config == nil {
		return false, "server config unavailable"
	}
	if !remoteLooksLikeGitStack(ctx, wd, remote, opts.Config, opts.Repo) {
		return false, "remote is not the inferred GitStack origin"
	}
	reviews, err := fetchReviews(ctx, opts.Config, opts.Repo, branch)
	if err != nil {
		return false, "server check unavailable; keeping remote"
	}
	if r := blockingReview(reviews, carves); r != "" {
		return false, fmt.Sprintf("server still reports open review %s; %s", r, openReviewRetire(r))
	}
	return forceableReviewGate(withoutCarves(reviews, carves), opts.Force)
}

// carveWhy is what cleanup says about an unpushed carve it abandons.
const carveWhy = "carved but never pushed, so it holds no commits; to push it from another clone, carve it again there"

// unpushedCarves names the open reviews in reviews that the signed-in user
// carved and never pushed: no patchset, so no commit, comment or approval
// can hang off them (issue #302). A carve whose push was refused, or that
// was dropped from the stack later, is left like this. Nothing lands one
// with the branch, so cleanup abandons them instead of refusing over them.
// Someone else's, and every review when gs cannot tell who is signed in,
// still block. A carve deferred with --no-push in another clone looks the
// same and is abandoned too; that clone carves it again (its commits stay
// there). A checkout of this repo holding one is safe: the branch is
// checked out there, which refuses the cleanup first.
func unpushedCarves(ctx context.Context, opts Options, reviews []reviewclient.ReviewSummary) []string {
	var empty []reviewclient.ReviewSummary
	for _, r := range reviews {
		if !closedStatus(r.Status) && len(r.Patchsets) == 0 {
			empty = append(empty, r)
		}
	}
	if len(empty) == 0 || opts.Config == nil {
		return nil
	}
	me, err := whoAmI(ctx, opts.Config)
	if err != nil || me == "" {
		return nil
	}
	var ids []string
	for _, r := range empty {
		if r.Author.ULID == me {
			ids = append(ids, r.ReviewID)
		}
	}
	return ids
}

// blockingReview returns the first open review that is not one of carves,
// or "".
func blockingReview(reviews []reviewclient.ReviewSummary, carves []string) string {
	for _, r := range reviews {
		if !closedStatus(r.Status) && !slices.Contains(carves, r.ReviewID) {
			return r.ReviewID
		}
	}
	return ""
}

// withoutCarves drops carves from reviews: they say nothing about whether
// the branch's work is done.
func withoutCarves(reviews []reviewclient.ReviewSummary, carves []string) []reviewclient.ReviewSummary {
	if len(carves) == 0 {
		return reviews
	}
	return slices.DeleteFunc(slices.Clone(reviews), func(r reviewclient.ReviewSummary) bool {
		return slices.Contains(carves, r.ReviewID)
	})
}

func closedStatus(status string) bool {
	switch status {
	case "landed", "merged", "abandoned":
		return true
	}
	return false
}

// abandonCarves abandons each unpushed carve right before cleanup deletes
// the branch. A failed abandon stops the cleanup with nothing deleted.
func abandonCarves(ctx context.Context, opts Options, out io.Writer, p *render.Renderer, carves []string) error {
	for _, id := range carves {
		if err := abandonReview(ctx, opts.Config, opts.Repo, id, "gs cleanup: "+carveWhy); err != nil {
			return fmt.Errorf("abandon %s (%s): %w; nothing was deleted\nnext: gs review abandon %s, then rerun gs cleanup", id, carveWhy, err, id)
		}
		_, _ = fmt.Fprintf(out, "%s %s (%s)\n", p.OK("abandoned"), id, carveWhy)
	}
	return nil
}

// whoAmI is the signed-in user's ULID; abandonReview abandons a review.
// Package-level vars so tests can stand in for the server.
var (
	whoAmI = func(ctx context.Context, cfg *config.Config) (string, error) {
		var me struct {
			ULID string `json:"ulid"`
		}
		if err := reviewclient.New(cfg).Do(ctx, "GET", "/me", nil, &me); err != nil {
			return "", err
		}
		return me.ULID, nil
	}
	abandonReview = func(ctx context.Context, cfg *config.Config, repo, reviewID, reason string) error {
		return reviewclient.New(cfg).Do(ctx, "POST", "/repos/"+repo+"/reviews/"+reviewID+"/abandon", map[string]any{"reason": reason}, nil)
	}
)

// openReviewNext is the way out of a refusal over an open review. A branch
// whose stack is done can still carry a review left over from an earlier
// stack on the same branch name (a stray, issue #301): nothing lands it with
// this branch, so abandoning it is how it stops blocking the cleanup.
func openReviewNext(reviewID string) string {
	return fmt.Sprintf("next: gs submit %s to land it, or %s; then rerun gs cleanup", reviewID, openReviewRetire(reviewID))
}

func openReviewRetire(reviewID string) string {
	return fmt.Sprintf("gs review abandon %s if it is left over from an earlier stack", reviewID)
}

// forceableReviewGate is the shared "does the review list permit deleting the
// remote branch" decision used by shouldDeleteRemoteBranch and
// remoteDeletionVerdict, once each has already refused any genuinely open
// review. A non-empty (and therefore all-closed, by that point) list always
// permits deletion. An empty list — the server has no review recorded for
// this branch at all, e.g. a GitHub-PR mirror review filed under the PR's
// synthetic gh-pr/<n> label instead of the branch's own name — is refused by
// default (nothing corroborates the branch is done), unless force is set:
// Options.Force lets a human vouch for a branch gs has no way to verify.
func forceableReviewGate(reviews []reviewclient.ReviewSummary, force bool) (bool, string) {
	if len(reviews) > 0 {
		return true, ""
	}
	return force, noClosedReviewsReason
}

// noClosedReviewsReason is forceableReviewGate's refusal reason: the one
// remote-keeping reason --force overrides.
const noClosedReviewsReason = "server did not report closed reviews"

// keptRemoteRefusal is the error for a by-name cleanup whose remote-deletion
// gate kept the only remaining copy of the branch, so the run deleted
// nothing. The zero-review case uses dry-run's wording and names --force;
// the other reasons (no server config, a non-GitStack remote, an unreachable
// server) are not --force-able, so they only name the reason.
func keptRemoteRefusal(remote, branch, reason string) error {
	if reason == noClosedReviewsReason {
		return fmt.Errorf("no local branch %s and the server reported no reviews for it; cannot verify it's landed, so the remote branch %s/%s was kept and nothing was deleted (use --force to delete anyway)", branch, remote, branch)
	}
	return fmt.Errorf("no local branch %s and the remote branch %s/%s was kept (%s); nothing was deleted", branch, remote, branch, reason)
}

// remoteBranchPresent reports whether remote still has branch, asking the
// remote itself (the remote-tracking ref can be stale either way, and a branch
// that was never pushed has none). Cleanup reports a kept or force-deleted
// remote branch only when this holds. It errs toward true: when the remote
// cannot be asked, assume the branch is there so a kept remote is still
// reported (and, with no local branch, refused) rather than passed over.
func remoteBranchPresent(ctx context.Context, wd, remote, branch string) bool {
	err := exec.CommandContext(ctx, "git", "-C", wd, "ls-remote", "--exit-code", remote, lane.For(ctx, wd, branch).TipRef()).Run()
	var exitErr *exec.ExitError
	// ls-remote --exit-code exits 2 when the remote answered with no match.
	return !errors.As(err, &exitErr) || exitErr.ExitCode() != 2
}

// remoteDeletionVerdict is shouldDeleteRemoteBranch for the by-name path,
// which has already fetched the review list (and already refused on open
// reviews).
func remoteDeletionVerdict(ctx context.Context, opts Options, wd, remote, branch string, reviews []reviewclient.ReviewSummary, serverChecked bool) (bool, string) {
	if opts.Config == nil {
		return false, "server config unavailable"
	}
	if !remoteLooksLikeGitStack(ctx, wd, remote, opts.Config, opts.Repo) {
		return false, "remote is not the inferred GitStack origin"
	}
	if !serverChecked {
		return false, "server check unavailable; keeping remote"
	}
	return forceableReviewGate(reviews, opts.Force)
}

// branchWorktree returns the path of the worktree that has branch checked
// out, or "" when no worktree does (or the listing fails).
func branchWorktree(ctx context.Context, wd, branch string) string {
	out, err := gitOutput(ctx, wd, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	var path string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "worktree "); ok {
			path = rest
			continue
		}
		if rest, ok := strings.CutPrefix(line, "branch "); ok && rest == "refs/heads/"+branch {
			return path
		}
	}
	return ""
}

// repoToplevel returns wd's worktree root, or "" when not in a worktree.
func repoToplevel(ctx context.Context, wd string) string {
	top, err := gitOutput(ctx, wd, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return top
}

// samePath compares two paths after resolving symlinks (macOS tempdirs are
// reached via /tmp -> /private/tmp, and git prints resolved paths).
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		ra = a
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		rb = b
	}
	return ra == rb
}

// contentBase names the branch a branch's content is judged against: the
// branch its stack landed into. That is the base the server's reviews on the
// branch carry (landed ones first: the local manifest is usually cleared by
// the time a stack has fully landed), else the local manifest's or pending
// base, else returnBase, the branch cleanup returns to. A stack that landed
// into release/1.x is judged against release/1.x, whose content the default
// branch may lack, while cleanup still returns to the default branch.
func contentBase(wd, branch, returnBase string, reviews []reviewclient.ReviewSummary) string {
	for _, landedOnly := range []bool{true, false} {
		for _, r := range reviews {
			if r.BaseBranch == "" || (landedOnly && r.Status != "landed" && r.Status != "merged") {
				continue
			}
			return r.BaseBranch
		}
	}
	m, err := manifest.LoadForBranch(wd, branch)
	if err != nil {
		m = nil
	}
	if b := stackbase.Explicit(wd, branch, m); b != "" {
		return b
	}
	return returnBase
}

// ContentBase is contentBase for callers outside cleanup (gs worktree
// remove): it asks the server for the branch's reviews when cfg is set.
func ContentBase(ctx context.Context, cfg *config.Config, repo, wd, branch, returnBase string) string {
	var reviews []reviewclient.ReviewSummary
	if cfg != nil && repo != "" {
		reviews, _ = fetchBranchReviews(ctx, cfg, repo, branch)
	}
	return contentBase(wd, branch, returnBase, reviews)
}

// contentBaseRef resolves the content base to a ref: returnRef when it is
// the return base, else origin/<base> fetched fresh (or the local branch).
func contentBaseRef(ctx context.Context, wd, remote, returnBase, returnRef, base string) (string, error) {
	if base == returnBase {
		return returnRef, nil
	}
	if err := trunk.Fetch(ctx, wd, remote, base); err != nil {
		return "", fmt.Errorf("fetch %s/%s (the branch the stack landed into): %w", remote, base, err)
	}
	for _, ref := range []string{"refs/remotes/" + remote + "/" + base, "refs/heads/" + base} {
		if trunk.RefExists(ctx, wd, ref) {
			return ref, nil
		}
	}
	return "", fmt.Errorf("the stack's base %s was not found locally or on %s", base, remote)
}

func fetchBranchReviews(ctx context.Context, cfg *config.Config, repoName, branch string) ([]reviewclient.ReviewSummary, error) {
	return reviewclient.BranchReviews(ctx, reviewclient.New(cfg), repoName, branch)
}

// remoteLooksLikeGitStack reports whether the configured remote plausibly
// points at the GitStack server from cfg. Package-level var so tests can pin
// the determination: a test remote cannot simultaneously parse as an http(s)
// GitStack origin and resolve to a local bare repo (`git remote get-url`
// reports the insteadOf-resolved URL — see TestForceableReviewGate), so the
// review-gate outcomes downstream of this check are otherwise unreachable
// end-to-end.
var remoteLooksLikeGitStack = func(ctx context.Context, wd, remote string, cfg *config.Config, repoName string) bool {
	if remote != "origin" {
		return false
	}
	if repoName == "" || repoutil.InferRepoFromOrigin(wd) != repoName {
		return false
	}
	remoteURL, err := gitOutput(ctx, wd, "remote", "get-url", remote)
	if err != nil {
		return false
	}
	remoteParsed, err := url.Parse(remoteURL)
	if err != nil || remoteParsed.Scheme == "" || remoteParsed.Host == "" {
		return false
	}
	serverParsed, err := url.Parse(cfg.Server)
	if err != nil || serverParsed.Scheme == "" || serverParsed.Host == "" {
		return false
	}
	return strings.EqualFold(remoteParsed.Scheme, serverParsed.Scheme) &&
		strings.EqualFold(remoteParsed.Host, serverParsed.Host)
}

func gitOutput(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func ensureClean(ctx context.Context, wd string) error {
	dirty, err := manifest.HasUserChanges(ctx, wd)
	if err != nil {
		return err
	}
	if dirty {
		return errors.New("worktree has uncommitted changes; commit or stash before cleanup")
	}
	return nil
}

func headBranch(ctx context.Context, wd string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// checkoutBase moves the local base branch onto the remote tip and leaves it
// checked out. When the base only needs to fast-forward (the common case) it
// does so. When local base has DIVERGED from origin — the post-squash-land
// case where a commit made on base was rewritten into a new squashed commit
// upstream — gs reconciles by resetting base to origin itself, so the user
// never needs the iron-rule-forbidden `git reset --hard`. The reset only runs
// when it is safe (base's unique content is already present upstream) or the
// caller passed --force-base; otherwise cleanup refuses and prints a gs-native
// recovery hint. The divergence/safety decision is made BEFORE any checkout so
// a refusal leaves HEAD where it was (still on the feature branch), keeping
// `gs cleanup --force-base` a valid next step.
func checkoutBase(ctx context.Context, wd, base, baseRef string, force bool, out io.Writer, p *render.Renderer) error {
	if !trunk.RefExists(ctx, wd, "refs/heads/"+base) {
		if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "checkout", "-q", "-B", base, baseRef).CombinedOutput(); err != nil {
			return fmt.Errorf("checkout %s: %w\n%s", base, err, cout)
		}
		return nil
	}
	diverged := trunk.Diverged(ctx, wd, "refs/heads/"+base, baseRef)
	if diverged && !force && !trunk.ChangesLanded(ctx, wd, base, baseRef) {
		return fmt.Errorf("local %s has diverged from %s and carries commits not present upstream; "+
			"refusing to discard them automatically\nnext: gs cleanup --force-base", base, shortRef(baseRef))
	}
	if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "checkout", "-q", base).CombinedOutput(); err != nil {
		return fmt.Errorf("checkout %s: %w\n%s", base, err, cout)
	}
	if !diverged {
		if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "merge", "--ff-only", "-q", baseRef).CombinedOutput(); err != nil {
			return fmt.Errorf("fast-forward %s to %s: %w\n%s", base, shortRef(baseRef), err, cout)
		}
		return nil
	}
	sha, err := trunk.RevParse(ctx, wd, baseRef)
	if err != nil {
		return err
	}
	if cout, err := exec.CommandContext(ctx, "git", "-C", wd, "reset", "--hard", "-q", sha).CombinedOutput(); err != nil {
		return fmt.Errorf("reconcile %s to %s: %w\n%s", base, shortRef(baseRef), err, cout)
	}
	_, _ = fmt.Fprintf(out, "%s %s to %s (local commits already landed upstream)\n", p.OK("reconciled"), base, shortRef(baseRef))
	return nil
}

// printDiscarded lists the commits on branch whose patches are missing from
// baseRef — the work `gs cleanup --discard-unlanded` is about to throw away —
// so the deletion carries informed consent. --cherry-pick drops commits with a
// patch-equivalent upstream, matching the cherry half of the ChangesLanded
// gate; commits squash-combined on the base are still listed, which overstates
// loss in the safe direction. Best-effort: an empty range or a git error
// simply skips the listing (the deletion still proceeds under the explicit
// flag).
func printDiscarded(ctx context.Context, wd string, out io.Writer, branch, baseRef string) {
	log, err := gitOutput(ctx, wd, "log", "--format=%h %s", "--reverse", "--right-only", "--cherry-pick", baseRef+"...refs/heads/"+branch)
	if err != nil || log == "" {
		return
	}
	_, _ = fmt.Fprintf(out, "discarding branch %s: these local commits are not on %s (they may still exist on the remote or as server patchset refs):\n", branch, shortRef(baseRef))
	for _, line := range strings.Split(log, "\n") {
		if line == "" {
			continue
		}
		_, _ = fmt.Fprintf(out, "  %s\n", line)
	}
}

func deleteLocalBranch(ctx context.Context, wd, branch string) error {
	if out, err := exec.CommandContext(ctx, "git", "-C", wd, "branch", "-D", branch).CombinedOutput(); err != nil {
		return fmt.Errorf("delete branch %s: %w\n%s", branch, err, out)
	}
	return nil
}

// deleteRemoteBranch deletes branch on remote and reports whether there was
// one to delete: a remote without the branch is not an error, but it is not a
// deletion to report either.
func deleteRemoteBranch(ctx context.Context, wd, remote, branch string) (bool, error) {
	target := branch
	if t := lane.For(ctx, wd, branch); t.IsLane() {
		// A contributor's lane: its tip ref on the server.
		if !remoteBranchPresent(ctx, wd, remote, branch) {
			return false, nil
		}
		target = t.TipRef()
	}
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "push", remote, "--delete", target).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "remote ref does not exist") || strings.Contains(msg, "not found") {
			return false, nil
		}
		return false, fmt.Errorf("%w: %s", err, msg)
	}
	return true, nil
}

func shortRef(ref string) string {
	ref = strings.TrimPrefix(ref, "refs/remotes/")
	ref = strings.TrimPrefix(ref, "refs/heads/")
	return ref
}
