package local

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The stack edits below (rebase, split, fold, reorder) are the bodies of
// the app handlers they replaced, moved here whole: the same checks in the
// same order under the same lock, each refusal the same *StackError.

// Rebase implements gitserver.Stacks. It replays the review's slice onto
// its base (the bottom review onto Onto, an upper review onto the current
// tip of the review below it), appends a rebase patchset, and advances the
// branch when the review is the top of the stack. With Retarget, Onto must
// be a branch and the review the bottom of its stack: Onto is validated
// like a pushed base before anything is rewritten and recorded as the
// stack's base, even when the rebase conflicts.
func (st *Stacks) Rebase(ctx context.Context, req gitserver.RebaseRequest) (_ gitserver.RebaseResult, err error) {
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.RebaseResult{}, err
	}
	defer st.srv.settleSize(ctx, req.Repo, bare, &err)
	repoQual := req.Repo.String()

	// Serialize against concurrent pushes/lands/lifecycle edits: a rebase moves
	// review refs and the branch tip. Everything below, the review's checks
	// included, reads through the one handle opened under the lock, after
	// the review's branch (and, for a retarget, the new base) is caught up.
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.RebaseResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.RebaseResult{}, internalErr("review_store", err)
	}
	defer h.Close()
	if owed, err = catchUpReviews(ctx, h, req.Repo, bare, req.DefaultBranch, req.ReviewID); err != nil {
		return gitserver.RebaseResult{}, catchUpStackErr(err)
	}
	if onto := strings.TrimPrefix(req.Onto, "refs/heads/"); req.Retarget && onto != req.DefaultBranch &&
		!store.ValidSHA(req.Onto) && refs.ValidBranchName(onto) == nil {
		more, err := catchUpFirst(ctx, h, req.Repo, bare, req.DefaultBranch, onto)
		owed = append(owed, more...)
		if err != nil {
			return gitserver.RebaseResult{}, catchUpStackErr(err)
		}
	}
	if e := st.authorizeReviews(ctx, req.Repo, h, req.ActorULID, req.ReviewID); e != nil {
		return gitserver.RebaseResult{}, e
	}
	target, _, err := h.LoadReview(ctx, req.ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.RebaseResult{}, stackErr(404, "unknown_review_id", "no such review", nil)
	}
	if err != nil {
		return gitserver.RebaseResult{}, internalErr("load", err)
	}
	if target.Status != store.StatusOpen {
		return gitserver.RebaseResult{}, stackErr(409, "not_open", "review is not open", nil)
	}
	if target.Origin == "github-pr" {
		return gitserver.RebaseResult{}, stackErr(409, "pr_synced_review",
			"This is a PR-synced review; rebase it on GitHub, not through gs.", nil)
	}

	branch := target.BranchName
	newBase := ""
	if req.Retarget {
		if newBase, err = checkRetarget(ctx, h, bare, repoQual, branch, req.ReviewID, req.Onto, req.DefaultBranch); err != nil {
			return gitserver.RebaseResult{}, err
		}
	}
	commitOpts, err := st.commitOptions(ctx, req.ActorULID)
	if err != nil {
		return gitserver.RebaseResult{}, internalErr("identity", err)
	}
	res, lerr := landing.RebaseReview(ctx, h, bare, repoQual, branch, req.ReviewID, req.Onto, newBase, commitOpts)
	if lerr != nil {
		return gitserver.RebaseResult{}, fromLandErr(lerr)
	}
	retargetErr := func() error {
		if newBase == "" {
			return nil
		}
		if err := retargetStack(ctx, h, bare, branch, newBase, req.DefaultBranch); err != nil {
			return stackErr(409, "retarget_incomplete",
				"rebased, but recording "+newBase+" as the stack's base failed ("+err.Error()+"); run the command again", nil)
		}
		return nil
	}
	out := gitserver.RebaseResult{
		StackChange: gitserver.StackChange{Branch: branch},
		ReviewID:    req.ReviewID,
		TipSHA:      res.NewTip,
		Patchset:    res.NewPatchsetNum,
		NoOp:        res.NoOp,
		Cleared:     res.Cleared,
		BaseBranch:  newBase,
	}
	if len(res.ConflictFiles) > 0 {
		if err := retargetErr(); err != nil {
			return gitserver.RebaseResult{}, err
		}
		out.NeedsRebase = []gitserver.NeedsRebase{{ReviewID: req.ReviewID, Files: res.ConflictFiles}}
		return out, nil
	}
	// The rebase advanced refs/heads/<branch> (top of stack): the mirror must
	// hear about the move like the land path's, or GitHub serves the stale tip
	// and CI never runs on the rebased commits. Rebasing the top
	// moved the branch onto the rebased stack; the manifest must follow or it
	// keeps the pre-rebase branch_tip.
	if res.BranchAdvanced && !res.NoOp {
		out.Moves = []gitserver.BranchMove{{Branch: branch, Old: res.OldBranchTip, New: res.NewTip}}
		syncManifestAfterServerMove(ctx, h, bare, branch)
	}
	if err := retargetErr(); err != nil {
		// The rebase itself committed: its branch move is still mirrored.
		if len(out.Moves) > 0 {
			st.publishMoves(ctx, h, req.Repo, gitserver.CauseRepair, req.ActorULID, out.Moves)
		}
		return gitserver.RebaseResult{}, err
	}
	if !res.NoOp {
		st.publishMoves(ctx, h, req.Repo, gitserver.CauseRestack, req.ActorULID, out.Moves)
		out.Patchsets = []gitserver.PatchsetAllocated{{ReviewID: req.ReviewID, Num: res.NewPatchsetNum, Kind: store.PatchsetKindRebase}}
	}
	return out, nil
}

// checkRetarget validates a retargeting rebase before anything moves: onto
// must name a branch, reviewID must be the bottom of branch's stack, and a
// base other than the repo default must pass store.CheckStackBase. It
// returns the base branch name.
func checkRetarget(ctx context.Context, h *store.Handle, bare, repoQual, branch, reviewID, onto, repoDefault string) (string, error) {
	base := strings.TrimPrefix(onto, "refs/heads/")
	if store.ValidSHA(onto) || refs.ValidBranchName(base) != nil {
		return "", stackErr(400, "bad_onto", "moving a stack to another base needs a branch name; got "+onto, nil)
	}
	stack, _, err := store.OpenStack(ctx, h, bare, repoQual, branch)
	if err != nil {
		return "", internalErr("list", err)
	}
	if len(stack) == 0 || stack[0].ReviewID != reviewID {
		return "", stackErr(409, "not_bottom", "the base belongs to the whole stack; retarget it from its bottom review (gs review rebase --stack --onto "+base+")", nil)
	}
	if base == repoDefault {
		return base, nil
	}
	if err := store.CheckStackBase(ctx, h, bare, branch, base, reviewpolicy.ManagedChecker(ctx, bare, repoDefault)); err != nil {
		var be *store.BaseError
		if errors.As(err, &be) {
			return "", stackErr(409, "bad_base", be.Msg, nil)
		}
		return "", internalErr("stack_base", err)
	}
	return base, nil
}

// retargetStack records base as the base of branch's stack: every open
// review on the branch takes it as BaseBranch, and the branch manifest names
// it (or names none when base is the repo default, which a manifest without
// a base means). Idempotent.
func retargetStack(ctx context.Context, h *store.Handle, bare, branch, base, repoDefault string) error {
	open, err := store.ListReviews(ctx, h, store.Filter{Branch: branch, Status: store.StatusOpen})
	if err != nil {
		return err
	}
	for _, rev := range open {
		if rev.BaseBranch == base {
			continue
		}
		if err := store.Mutate(ctx, h, rev.ReviewID, func(rec *store.Review) error {
			rec.BaseBranch = base
			return nil
		}); err != nil {
			return fmt.Errorf("set %s base: %w", rev.ReviewID, err)
		}
	}
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return err
	}
	oldBlob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil // nothing pushed yet: the first push names the base
	}
	if err != nil {
		return err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", oldBlob)
	if err != nil {
		return fmt.Errorf("read manifest %s: %w", oldBlob, err)
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return err
	}
	want := base
	if base == repoDefault {
		want = ""
	}
	if m.Base == want {
		return nil
	}
	m.Base = want
	next, err := manifest.MarshalBlob(m)
	if err != nil {
		return err
	}
	nextBlob, err := refs.HashObject(ctx, bare, next)
	if err != nil {
		return err
	}
	return socket.RewriteManifestRef(ctx, h, bare, branch, nextBlob, oldBlob)
}

// SplitReview implements gitserver.Stacks. It carves a new review record
// directly above ReviewID for the commits after AtSHA and shifts every open
// review above the source up by one; the author's next push moves the
// commits into it.
func (st *Stacks) SplitReview(ctx context.Context, req gitserver.SplitRequest) (_ gitserver.StackChange, err error) {
	if code, msg, ok := store.CheckMergeKind(req.MergeKind); !ok {
		return gitserver.StackChange{}, stackErr(400, code, msg, nil)
	}
	if e := textErr(map[string]string{"title": req.Title}); e != nil {
		return gitserver.StackChange{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	repoQual := req.Repo.String()
	// Serialize against concurrent pushes/lands/lifecycle edits on this repo:
	// these mutations touch multiple review refs and must not interleave.
	defer st.srv.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.StackChange{}, internalErr("review_store", err)
	}
	defer h.Close()
	if owed, err = catchUpReviews(ctx, h, req.Repo, bare, "", req.ReviewID); err != nil {
		return gitserver.StackChange{}, catchUpStackErr(err)
	}
	if e := st.authorizeReviews(ctx, req.Repo, h, req.ActorULID, req.ReviewID); e != nil {
		return gitserver.StackChange{}, e
	}
	src, _, err := h.LoadReview(ctx, req.ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.StackChange{}, stackErr(404, "unknown_review_id", "no such review", nil)
	}
	if err != nil {
		return gitserver.StackChange{}, internalErr("load", err)
	}
	if src.Origin == "github-pr" {
		return gitserver.StackChange{}, stackErr(409, "pr_synced_review",
			fmt.Sprintf("This is a PR-synced review (#%s). You can't split it into multiple reviews. Eject it to a GitStack review stack first.", src.OriginRef), nil)
	}
	if len(src.Patchsets) == 0 {
		return gitserver.StackChange{}, stackErr(409, "no_patchsets", "review has no patchsets to split from", nil)
	}
	ps := src.Patchsets[len(src.Patchsets)-1]
	if ps.TipSHA == req.AtSHA {
		return gitserver.StackChange{}, stackErr(400, "at_tip", "cannot split at the tip", nil)
	}
	if !slices.Contains(ps.CommitSHAs, req.AtSHA) {
		return gitserver.StackChange{}, stackErr(400, "at_commit_not_in_slice", "at_commit_sha is not in this review's slice", nil)
	}
	authorULID := req.ActorULID
	if authorULID == "" {
		authorULID = src.AuthorULID
	}
	mergeKind := req.MergeKind
	if mergeKind == "" {
		mergeKind = src.DefaultMergeKind
	}
	// The new review's number, the shift of the reviews above the source
	// and the new record are one unit of work: on Postgres a split happens
	// whole or not at all, and no number is spent on one that failed.
	var (
		newRec  *store.Review
		version string
	)
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		num, err := w.AllocateReviewID(ctx)
		if err != nil {
			return unitStep("allocator", err)
		}
		// The new review takes the slot directly above the split source, so
		// every open review that was above the source must shift up by one —
		// otherwise the stack's positions collide and landing rejects it as
		// non-contiguous.
		siblings, err := store.ListReviews(ctx, w, store.Filter{
			Repo: repoQual, Branch: src.BranchName, Status: store.StatusOpen,
		})
		if err != nil {
			return unitStep("list_siblings", err)
		}
		for _, sib := range siblings {
			if sib.PositionInStack <= src.PositionInStack {
				continue
			}
			if _, _, err := store.MutateIn(ctx, w, sib.ReviewID, func(rec *store.Review) error {
				rec.PositionInStack++
				return nil
			}); err != nil {
				return unitStep("renumber", err)
			}
		}
		newRec = &store.Review{
			ReviewID:         fmt.Sprintf("R%d", num),
			Repo:             src.Repo,
			BranchName:       src.BranchName,
			BaseBranch:       src.BaseBranch,
			PositionInStack:  src.PositionInStack + 1,
			AuthorULID:       authorULID,
			Title:            req.Title,
			Status:           store.StatusOpen,
			CreatedAt:        src.CreatedAt,
			DefaultMergeKind: mergeKind,
		}
		// The review split off starts from the stack's reviewer list.
		if err := store.SeedReviewers(ctx, w, newRec); err != nil {
			return unitStep("reviewers", err)
		}
		if version, err = w.SaveReview(ctx, newRec, ""); err != nil {
			return unitStep("save_new", err)
		}
		return nil
	}); err != nil {
		return gitserver.StackChange{}, unitErr("split", err)
	}
	st.publishMoves(ctx, h, req.Repo, gitserver.CauseReview, req.ActorULID, nil)
	return gitserver.StackChange{
		Branch:  src.BranchName,
		Reviews: []gitserver.ReviewRecord{{Review: *newRec, Version: version}},
	}, nil
}

// FoldReviews implements gitserver.Stacks: Upper is abandoned as merged
// into the adjacent Lower, which takes Title when one is given.
func (st *Stacks) FoldReviews(ctx context.Context, req gitserver.FoldRequest) (_ gitserver.StackChange, err error) {
	if e := textErr(map[string]string{"title": req.Title}); e != nil {
		return gitserver.StackChange{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	repoQual := req.Repo.String()
	defer st.srv.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.StackChange{}, internalErr("review_store", err)
	}
	defer h.Close()
	if owed, err = catchUpReviews(ctx, h, req.Repo, bare, "", req.Lower, req.Upper); err != nil {
		return gitserver.StackChange{}, catchUpStackErr(err)
	}
	if e := st.authorizeReviews(ctx, req.Repo, h, req.ActorULID, req.Lower, req.Upper); e != nil {
		return gitserver.StackChange{}, e
	}
	lower, _, err := h.LoadReview(ctx, req.Lower)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.StackChange{}, stackErr(404, "unknown_review_id", "lower not found", nil)
	}
	if err != nil {
		return gitserver.StackChange{}, internalErr("load_lower", err)
	}
	upper, _, err := h.LoadReview(ctx, req.Upper)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.StackChange{}, stackErr(404, "unknown_review_id", "upper not found", nil)
	}
	if err != nil {
		return gitserver.StackChange{}, internalErr("load_upper", err)
	}
	if upper.BranchName != lower.BranchName {
		return gitserver.StackChange{}, stackErr(400, "different_branches", "reviews must be on the same branch", nil)
	}
	// Heal position gaps before judging adjacency, then reload both, retitle
	// the lower and abandon the upper, in one unit of work (the manifest the
	// heal reads is read before it): on Postgres a fold happens whole or not
	// at all.
	rows, err := store.ManifestRows(ctx, bare, lower.BranchName)
	if err != nil {
		return gitserver.StackChange{}, internalErr("compact_positions", err)
	}
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		if err := store.CompactOpenPositionsIn(ctx, w, rows, repoQual, lower.BranchName); err != nil {
			return unitStep("compact_positions", err)
		}
		if lower, _, err = w.LoadReview(ctx, lower.ReviewID); err != nil {
			return unitStep("load_lower", err)
		}
		if upper, _, err = w.LoadReview(ctx, upper.ReviewID); err != nil {
			return unitStep("load_upper", err)
		}
		if upper.PositionInStack != lower.PositionInStack+1 {
			return errNotAdjacent
		}
		if req.Title != "" {
			if _, _, err := store.MutateIn(ctx, w, lower.ReviewID, func(rec *store.Review) error {
				if rec.Title != req.Title {
					rec.Title = req.Title
					rec.MarkEdited(time.Now())
				}
				return nil
			}); err != nil {
				return unitStep("update_lower", err)
			}
		}
		if _, _, err := store.MutateIn(ctx, w, upper.ReviewID, func(rec *store.Review) error {
			rec.Status = store.StatusAbandoned
			rec.AbandonedReason = "merged into " + lower.ReviewID
			return nil
		}); err != nil {
			return unitStep("abandon_upper", err)
		}
		return nil
	}); err != nil {
		if errors.Is(err, errNotAdjacent) {
			return gitserver.StackChange{}, stackErr(400, "not_adjacent", "reviews must be adjacent in the stack", nil)
		}
		return gitserver.StackChange{}, unitErr("fold", err)
	}
	st.publishMoves(ctx, h, req.Repo, gitserver.CauseReview, req.ActorULID, nil)
	return gitserver.StackChange{Branch: lower.BranchName}, nil
}

// ReorderStack implements gitserver.Stacks: Order must name reviews on
// Branch whose tips descend from one another in that order; their
// positions become 1..n.
func (st *Stacks) ReorderStack(ctx context.Context, req gitserver.ReorderRequest) (_ gitserver.StackChange, err error) {
	if e := st.authorizeStack(ctx, req.Repo, req.ActorULID, req.Branch); e != nil {
		return gitserver.StackChange{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer st.srv.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.StackChange{}, internalErr("review_store", err)
	}
	defer h.Close()
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, "", req.Branch); err != nil {
		return gitserver.StackChange{}, catchUpStackErr(err)
	}
	if e := st.authorizeReviews(ctx, req.Repo, h, req.ActorULID, req.Order...); e != nil {
		return gitserver.StackChange{}, e
	}
	loaded := make([]*store.Review, len(req.Order))
	for i, id := range req.Order {
		if !reviewid.Valid(id) {
			return gitserver.StackChange{}, stackErr(400, "invalid_review", id, nil)
		}
		rec, _, err := h.LoadReview(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return gitserver.StackChange{}, stackErr(404, "unknown_review_id", id, nil)
		}
		if err != nil {
			return gitserver.StackChange{}, internalErr("load", err)
		}
		if rec.BranchName != req.Branch {
			return gitserver.StackChange{}, stackErr(400, "different_branches", id+" is not on "+req.Branch, nil)
		}
		loaded[i] = rec
	}
	tipOf := func(rev *store.Review) string {
		if len(rev.Patchsets) == 0 {
			return ""
		}
		return rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	}
	for i := 0; i+1 < len(loaded); i++ {
		lo, hi := tipOf(loaded[i]), tipOf(loaded[i+1])
		if lo == "" || hi == "" {
			return gitserver.StackChange{}, stackErr(400, "invalid_reorder", "cannot order reviews without patchsets", nil)
		}
		if lo == hi {
			continue
		}
		ok, err := isAncestor(ctx, bare, lo, hi)
		if err != nil {
			return gitserver.StackChange{}, internalErr("ancestry", err)
		}
		if !ok {
			return gitserver.StackChange{}, stackErr(400, "invalid_reorder",
				loaded[i].ReviewID+" tip is not an ancestor of "+loaded[i+1].ReviewID+" tip", nil)
		}
	}
	// The new positions in one unit of work: on Postgres the stack takes its
	// new order whole or keeps the old one.
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		for i, rec := range loaded {
			want := i + 1
			if rec.PositionInStack == want {
				continue
			}
			if _, _, err := store.MutateIn(ctx, w, rec.ReviewID, func(rec *store.Review) error {
				rec.PositionInStack = want
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return gitserver.StackChange{}, internalErr("update_position", err)
	}
	return gitserver.StackChange{Branch: req.Branch}, nil
}
