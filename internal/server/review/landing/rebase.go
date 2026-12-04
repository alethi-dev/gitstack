package landing

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// RebaseResult reports the outcome of a single-review server-side rebase.
// ConflictFiles is non-empty when the slice did not apply cleanly; in that case
// the review is flagged needs_rebase and no refs move (the caller maps it to a
// 409). NoOp is true when the slice already sat on the correct base, so nothing
// was rewritten. Cleared is true when a NoOp still cleared a stale needs_rebase
// flag, so the caller emits an event to refresh subscribers. BranchAdvanced is
// true when the rebase moved refs/heads/<branch> (only a clean top-of-stack
// rebase does); OldBranchTip is then the pre-rebase tip the CAS expected, so
// the caller can mirror the ref move with an accurate pre-image (issue #243).
type RebaseResult struct {
	ReviewID       string
	NewTip         string
	NewPatchsetNum int
	ConflictFiles  []string
	NoOp           bool
	Cleared        bool
	BranchAdvanced bool
	OldBranchTip   string
}

// ontoRevSpec turns a caller-supplied rebase target into the revision spec
// handed to git. A full lowercase hex object id is used as-is; anything else
// must be a branch name (optionally already refs/heads/-prefixed) that passes
// refs.ValidBranchName, and is returned as refs/heads/<name>^{commit}. ok is
// false for an empty value, an option-shaped value, or any other shape.
func ontoRevSpec(target string) (spec string, ok bool) {
	if store.ValidSHA(target) {
		return target + "^{commit}", true
	}
	name := strings.TrimPrefix(target, "refs/heads/")
	if refs.ValidBranchName(name) != nil {
		return "", false
	}
	return "refs/heads/" + name + "^{commit}", true
}

// RebaseReview replays review reviewID's latest slice onto its correct base and,
// on a clean rebase, appends a rebase patchset (+ pin) and — when reviewID is the
// top of the open stack — advances refs/heads/<branch> to the new tip.
//
// The effective base is `onto` (resolved; defaults to the review's base branch)
// for the bottom review and the current tip of the review directly below for an
// upper review. The bottom's `onto` must be the tip of the branch the stack
// lands into, or a commit already on it: landsInto names that branch, the
// review's BaseBranch when "" (a retarget passes the new base). A base off
// that branch would record commits under the review that its diff, its
// approvals and the landing policy never see, and the land would carry them
// in. That is what keeps the documented bottom-up
// `gs review rebase --stack --onto main` loop connected: the client rebases each
// review in turn, and by the time the top is rebased every lower review already
// carries its rebased tip, so the branch advances once to a fully rebased stack.
//
// A textual conflict flags the review needs_rebase (RebaseOntoSHA/ConflictFiles)
// and returns ConflictFiles with no error and no ref move, mirroring the flagged
// shape a landing restack produces. The client's syncop reconcile path then
// leaves that review for a manual rebase. Caller MUST hold the repo's
// write lock (repolock.Acquire, bare its Dir) and h, the operation's
// handle on the repo's review data, which every record read and write
// goes through.
func RebaseReview(ctx context.Context, h *store.Handle, bare, repoQual, branch, reviewID, onto, landsInto string, opts gitcmd.CommitOptions) (*RebaseResult, *LandErr) {
	// The review below is the one below in the stack the manifest lists; a
	// stray (issue #301) is never a rebase base.
	open, _, err := store.OpenStack(ctx, h, bare, repoQual, branch)
	if err != nil {
		return nil, &LandErr{500, "list", err.Error(), nil}
	}
	idx := -1
	for i, rv := range open {
		if rv.ReviewID == reviewID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, &LandErr{404, "unknown_review_id", "no such open review on branch", nil}
	}

	rev, version, err := h.LoadReview(ctx, reviewID)
	if err != nil {
		return nil, &LandErr{500, "load", err.Error(), nil}
	}
	if len(rev.Patchsets) == 0 {
		return nil, &LandErr{409, "no_patchsets", "review has no patchsets to rebase", nil}
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]

	// Resolve the effective base: `onto` for the bottom review, else the current
	// tip of the review directly below it.
	var base string
	if idx == 0 {
		target := onto
		if target == "" {
			target = rev.BaseBranch
		}
		// The request field is caller-supplied: validate its shape and turn a
		// branch name into refs/heads/<name> BEFORE git sees it, so an
		// option-shaped value is refused here rather than by rev-parse.
		spec, ok := ontoRevSpec(target)
		if !ok {
			return nil, &LandErr{400, "bad_onto", "onto must be a full commit SHA or a branch name (refs/heads/ only, no leading dash); got " + target, nil}
		}
		base, err = refs.GitOut(ctx, bare, "rev-parse", "--verify", "--end-of-options", spec)
		if err != nil {
			return nil, &LandErr{400, "bad_onto", "cannot resolve onto target " + target, nil}
		}
		if landsInto == "" {
			landsInto = rev.BaseBranch
		}
		if lerr := checkOntoOnBase(ctx, bare, target, base, landsInto); lerr != nil {
			return nil, lerr
		}
	} else {
		below := open[idx-1]
		if len(below.Patchsets) == 0 {
			return nil, &LandErr{409, "no_patchsets", "review below " + below.ReviewID + " has no patchsets", nil}
		}
		base = below.Patchsets[len(below.Patchsets)-1].TipSHA
	}

	// Rebasing the top review advances refs/heads/<branch> at the end. Check
	// the ref is where this rebase expects it BEFORE rewriting anything: the
	// old flow persisted the rebase patchset first and only then failed the
	// branch CAS, leaving the review store on rebased tips the branch never
	// adopted — a self-inconsistent server every client then hydrated
	// (issue #242). The final CAS below still guards the remaining window.
	isTop := idx == len(open)-1
	if isTop {
		cur, err := refs.ReadTip(ctx, bare, refs.StackTipRef(branch))
		if err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
			// An infra failure is not divergence: a 409 "retry" would loop a
			// client against a permanent error. A missing ref stays in the
			// refuse bucket below — there is nothing to advance.
			return nil, &LandErr{500, "read_ref", err.Error(), nil}
		}
		if err != nil || cur != ps.TipSHA {
			return nil, &LandErr{409, "branch_moved", "branch advanced concurrently; retry", nil}
		}
	}

	newTip, conflicts, rerr := TryRebaseSliceWithOptions(ctx, bare, &ps, base, opts)
	if merge := (*MergeInSliceError)(nil); errors.As(rerr, &merge) {
		return nil, mergeInReview(reviewID, merge.Merge)
	}
	if rerr != nil {
		return nil, &LandErr{500, "rebase", rerr.Error(), nil}
	}
	if len(conflicts) > 0 {
		// Flag the review for a manual rebase; move no refs.
		merr := store.Mutate(ctx, h, reviewID, func(rec *store.Review) error {
			rec.NeedsRebase = true
			rec.RebaseOntoSHA = base
			rec.RebaseConflictFiles = conflicts
			return nil
		})
		if merr != nil {
			return nil, &LandErr{500, "flag_needs_rebase", merr.Error(), nil}
		}
		return &RebaseResult{ReviewID: reviewID, ConflictFiles: conflicts}, nil
	}

	// Clean rebase. If the tip did not move, the slice was already on `base`;
	// clear any stale needs_rebase flag but append no patchset and move no refs.
	if newTip == ps.TipSHA {
		cleared := false
		if rev.NeedsRebase {
			if err := store.Mutate(ctx, h, reviewID, func(rec *store.Review) error {
				rec.NeedsRebase = false
				rec.RebaseOntoSHA = ""
				rec.RebaseConflictFiles = nil
				return nil
			}); err != nil {
				return nil, &LandErr{500, "clear_needs_rebase", err.Error(), nil}
			}
			cleared = true
		}
		return &RebaseResult{ReviewID: reviewID, NewTip: newTip, NoOp: true, Cleared: cleared}, nil
	}

	newTipTree, err := refs.GitOut(ctx, bare, "rev-parse", newTip+"^{tree}")
	if err != nil {
		return nil, &LandErr{500, "resolve_tip_tree", err.Error(), nil}
	}
	baseTree, err := refs.GitOut(ctx, bare, "rev-parse", base+"^{tree}")
	if err != nil {
		return nil, &LandErr{500, "resolve_base_tree", err.Error(), nil}
	}
	revList, err := refs.GitOut(ctx, bare, "rev-list", base+".."+newTip)
	if err != nil {
		return nil, &LandErr{500, "rev_list", err.Error(), nil}
	}
	commitSHAs := refs.ReverseLines(refs.SplitLines(strings.TrimSpace(revList)))

	newNum := ps.Num + 1
	now := time.Now().UTC().Format(time.RFC3339)
	origNeedsRebase, origOntoSHA, origConflictFiles := rev.NeedsRebase, rev.RebaseOntoSHA, rev.RebaseConflictFiles
	rev.NeedsRebase = false
	rev.RebaseConflictFiles = nil
	rev.RebaseOntoSHA = ""
	rev.Patchsets = append(rev.Patchsets, store.Patchset{
		Num: newNum, Kind: store.PatchsetKindRebase,
		TipSHA: newTip, TipTreeSHA: newTipTree,
		BaseSHA: base, BaseTreeSHA: baseTree, CommitSHAs: commitSHAs,
		OldTipSHA: ps.TipSHA, BranchPushID: "server-rebase-" + reviewID,
		CreatedAt: now, PushedByULID: "server",
	})
	// Pin the new tip BEFORE saving the record so a crash never leaves a saved
	// patchset whose commit is unreachable and gc-able.
	if err := store.WritePatchsetPin(ctx, bare, reviewID, newNum, newTip); err != nil {
		return nil, &LandErr{500, "pin", err.Error(), nil}
	}
	if _, err := store.SaveReview(ctx, h, rev, version); err != nil {
		// Roll back the pin we just wrote so an aborted rebase leaves no reachable
		// orphan tip. SaveReview's CAS can lose to a concurrent meta edit that does
		// not take repolock (add/remove reviewer), so this is reachable.
		if pinRef, perr := refs.PatchsetRef(reviewID, newNum); perr == nil {
			_ = deleteRefServer(ctx, bare, pinRef)
		}
		return nil, &LandErr{409, "contention", "review changed concurrently; retry", nil}
	}

	// Advance the branch ref only when the top of the stack was rebased — its new
	// tip is the fully rebased stack. Rebasing a lower review leaves the branch on
	// the (still valid) old top; the bottom-up loop moves it when it reaches the top.
	// CAS against the pre-rebase tip (ps.TipSHA, which is the top review's current
	// branch tip): receive-pack writes branch refs after the pre-receive hook
	// releases repolock, so an unguarded update could clobber a concurrent raw push.
	// A CAS loss rolls the record and pin back — the persisted patchset must never
	// outlive the ref move it described (issue #242).
	if isTop {
		if err := UpdateRefCAS(ctx, bare, refs.StackTipRef(branch), newTip, ps.TipSHA); err != nil {
			rollbackRebasePersist(ctx, h, bare, reviewID, newNum, rebaseFlags{
				NeedsRebase:   origNeedsRebase,
				OntoSHA:       origOntoSHA,
				ConflictFiles: origConflictFiles,
			})
			return nil, &LandErr{409, "branch_moved", "branch advanced concurrently; retry", nil}
		}
	}

	res := &RebaseResult{ReviewID: reviewID, NewTip: newTip, NewPatchsetNum: newNum}
	if isTop {
		res.BranchAdvanced = true
		res.OldBranchTip = ps.TipSHA
	}
	return res, nil
}

// checkOntoOnBase refuses base, the commit a bottom review's `onto` (target,
// as the caller wrote it) resolved to, unless it is the tip of landsInto or
// an ancestor of that tip.
func checkOntoOnBase(ctx context.Context, bare, target, base, landsInto string) *LandErr {
	details := map[string]any{"onto": target, "base_branch": landsInto}
	if refs.ValidBranchName(landsInto) != nil {
		return &LandErr{409, "onto_not_on_base", "the review records no branch it lands into, so it cannot be rebased onto " + target, details}
	}
	tip, err := refs.ReadTip(ctx, bare, "refs/heads/"+landsInto)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return &LandErr{409, "onto_not_on_base", "the stack lands into " + landsInto + ", which no longer exists; move the stack with gs review rebase --stack --onto <branch>", details}
	}
	if err != nil {
		return &LandErr{500, "read_ref", err.Error(), nil}
	}
	ok, err := GitIsAncestor(ctx, bare, base, tip)
	if err != nil {
		return &LandErr{500, "ancestry", err.Error(), nil}
	}
	if !ok {
		return &LandErr{400, "onto_not_on_base", "onto " + target + " is not on " + landsInto + ", the branch the stack lands into: the bottom review rebases onto " +
			landsInto + " or a commit already on it. To move the stack to another branch, run gs review rebase --stack --onto <branch>", details}
	}
	return nil
}

// rebaseFlags is the needs-rebase triple a rollback restores.
type rebaseFlags struct {
	NeedsRebase   bool
	OntoSHA       string
	ConflictFiles []string
}

// rollbackRebasePersist undoes the persisted half of a top-review rebase whose
// branch CAS lost the race: pop the just-appended patchset, restore the
// needs-rebase flags, and drop the patchset pin. The pin is deleted only after
// the record no longer references the patchset — the reverse order would leave
// a referenced commit unpinned and gc-able. A failed rollback leaves exactly
// the record-ahead-of-ref state this exists to prevent (issue #242), so it is
// loudly logged: the 409 the caller returns says "retry", and a retry against
// the phantom patchset can never succeed.
func rollbackRebasePersist(ctx context.Context, h *store.Handle, bare, reviewID string, num int, orig rebaseFlags) {
	merr := store.Mutate(ctx, h, reviewID, func(rec *store.Review) error {
		if n := len(rec.Patchsets); n > 0 && rec.Patchsets[n-1].Num == num {
			rec.Patchsets = rec.Patchsets[:n-1]
		}
		rec.NeedsRebase = orig.NeedsRebase
		rec.RebaseOntoSHA = orig.OntoSHA
		rec.RebaseConflictFiles = orig.ConflictFiles
		return nil
	})
	if merr != nil {
		log.WarnContext(ctx, "rebase: rollback after branch CAS loss failed; review record retains a patchset the branch never adopted",
			"review_id", reviewID, "patchset", num, "err", merr)
		return
	}
	if pinRef, perr := refs.PatchsetRef(reviewID, num); perr == nil {
		_ = deleteRefServer(ctx, bare, pinRef)
	}
}
