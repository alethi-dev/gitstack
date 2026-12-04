package local

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Abandon implements gitserver.Stacks: one locked multi-ref transaction
// that drops the review's manifest row, moves the branch down when it was
// the top, gives the review above it the abandoned slice as a new patchset
// (withdrawing its LGTMs), marks the review abandoned and renumbers the
// stack. A branch-ref CAS that loses, or a manifest rewrite that races a
// push, rolls back and refuses before any record is touched.
func (st *Stacks) Abandon(ctx context.Context, req gitserver.AbandonRequest) (_ gitserver.StackChange, err error) {
	if e := textErr(map[string]string{"abandon reason": req.Reason}); e != nil {
		return gitserver.StackChange{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	repoQual := req.Repo.String()
	now := time.Now().UTC()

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
	// Record what the review's branch owes first: the abandon rewrites its
	// manifest, and a server write over an unrecorded push would leave that
	// push to be recorded later as the system user's, its resolves lost.
	// Authorization comes after, so a review only that push carries is
	// asked about once its record exists.
	if owed, err = catchUpReviews(ctx, h, req.Repo, bare, "", req.ReviewID); err != nil {
		return gitserver.StackChange{}, catchUpStackErr(err)
	}
	if e := st.authorizeReviews(ctx, req.Repo, h, req.ActorULID, req.ReviewID); e != nil {
		return gitserver.StackChange{}, e
	}
	// A stack a server-side land or rebase moved before the manifest was kept
	// in step (issue #295) still carries the pre-move branch_tip and tips;
	// the abandon below trusts both, so heal first.
	//
	// The review counts as completing its stack for the fixes autoclose only
	// when it holds a manifest row: a stray whose row a push dropped belongs to
	// a past incarnation of the branch. Read the rows after the heal and before
	// the abandon rewrites them.
	var completed []string
	if rec, _, lerr := h.LoadReview(ctx, req.ReviewID); lerr == nil && rec.Status == store.StatusOpen {
		st.healServerMovedStack(ctx, req.Repo, h, bare, repoQual, rec.BranchName)
		completed = manifestRows(ctx, bare, rec.BranchName, req.ReviewID)
	}
	result, err := abandonReviewAndRewriteStack(ctx, bare, h, req.ReviewID, req.ActorULID, req.ByOwner, req.Reason, now)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return gitserver.StackChange{}, stackErr(404, "unknown_review_id", "no such review", nil)
	case errors.Is(err, socket.ErrManifestContention):
		// Manifest contention (issue #167): the rewrite raced a concurrent
		// manifest write. Nothing was mutated, so this is cleanly retriable.
		return gitserver.StackChange{}, stackErr(409, "manifest_contention", "the branch's reviews changed concurrently; retry the abandon in a moment", nil)
	case errors.Is(err, errBranchRefDiverged):
		return gitserver.StackChange{}, stackErr(409, "branch_ref_diverged", "the branch ref does not match the stack manifest; run 'gs sync' then 'gs push' to republish the stack, and retry the abandon", nil)
	case errors.Is(err, errNotOpen):
		return gitserver.StackChange{}, stackErr(409, "not_open", "review is not open", nil)
	case errors.Is(err, errNotAuthor):
		return gitserver.StackChange{}, stackErr(403, "not_author_or_admin", "only the author or a repo owner may abandon", nil)
	case err != nil:
		return gitserver.StackChange{}, internalErr("abandon", err)
	}
	// The abandon moved refs/heads/<branch> down to the new branch_tip: the
	// mirror must follow, or GitHub keeps serving the abandoned slice as the
	// branch head (issue #243). The app mirrors it under this lock, so
	// mirror order tracks ref-move order, and retires stale CI requests.
	var moves []gitserver.BranchMove
	if result.BranchRefMoved {
		moves = append(moves, gitserver.BranchMove{Branch: result.Branch, Old: result.OldBranchTip, New: result.NewBranchTip})
	}
	st.publishMoves(ctx, h, req.Repo, gitserver.CauseAbandon, req.ActorULID, moves)
	out := gitserver.StackChange{Branch: result.Branch, Moves: moves, Completed: completed}
	if result.AbsorbedPatchset != nil {
		out.Patchsets = []gitserver.PatchsetAllocated{*result.AbsorbedPatchset}
	}
	return out, nil
}

var (
	errNotOpen   = errors.New("not_open")
	errNotAuthor = errors.New("not_author_or_admin")
	// errBranchRefDiverged reports that refs/heads/<branch> did not match
	// the manifest's branch_tip when an abandon-of-top tried to move it.
	// Nothing was mutated.
	errBranchRefDiverged = errors.New("branch ref diverged from manifest branch_tip")
)

type abandonRewriteResult struct {
	Branch           string
	AbsorbedPatchset *gitserver.PatchsetAllocated
	// BranchRefMoved is true when the abandon moved refs/heads/<branch> down
	// to the new branch_tip (abandon-of-top); OldBranchTip/NewBranchTip are
	// then the move's endpoints.
	BranchRefMoved bool
	OldBranchTip   string
	NewBranchTip   string
}

func abandonReviewAndRewriteStack(ctx context.Context, bare string, h *store.Handle, reviewID, authorULID string, byOwner bool, reason string, now time.Time) (abandonRewriteResult, error) {
	rec, _, err := h.LoadReview(ctx, reviewID)
	if err != nil {
		return abandonRewriteResult{}, err
	}
	if rec.Status != store.StatusOpen {
		return abandonRewriteResult{}, errNotOpen
	}
	if !byOwner && authorULID != "" && rec.AuthorULID != "" && rec.AuthorULID != authorULID {
		return abandonRewriteResult{}, errNotAuthor
	}

	rewrite, err := rewriteManifestForAbandon(ctx, bare, h, rec.BranchName, reviewID, authorULID, now)
	if err != nil {
		return abandonRewriteResult{}, err
	}

	if err := store.Mutate(ctx, h, reviewID, func(rec *store.Review) error {
		if rec.Status != store.StatusOpen {
			return errNotOpen
		}
		rec.Status = store.StatusAbandoned
		rec.AbandonedAt = now.Format(time.RFC3339)
		rec.AbandonedReason = reason
		return nil
	}); err != nil {
		return abandonRewriteResult{}, err
	}

	if err := renumberOpenManifestReviews(ctx, h, rewrite.Rows); err != nil {
		return abandonRewriteResult{}, err
	}
	return abandonRewriteResult{
		Branch:           rec.BranchName,
		AbsorbedPatchset: rewrite.AbsorbedPatchset,
		BranchRefMoved:   rewrite.BranchRefMoved,
		OldBranchTip:     rewrite.OldBranchTip,
		NewBranchTip:     rewrite.NewBranchTip,
	}, nil
}

type abandonManifestRewrite struct {
	Rows             []manifest.ManifestRow
	AbsorbedPatchset *gitserver.PatchsetAllocated
	BranchRefMoved   bool
	OldBranchTip     string
	NewBranchTip     string
}

func rewriteManifestForAbandon(ctx context.Context, bare string, h *store.Handle, branch, reviewID, actorULID string, now time.Time) (abandonManifestRewrite, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return abandonManifestRewrite{}, err
	}
	oldBlob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return abandonManifestRewrite{}, nil
	}
	if err != nil {
		return abandonManifestRewrite{}, err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", oldBlob)
	if err != nil {
		return abandonManifestRewrite{}, err
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return abandonManifestRewrite{}, err
	}
	oldTip := m.BranchTip

	idx := -1
	for i, row := range m.Reviews {
		if row.ReviewID == reviewID {
			idx = i
			break
		}
	}
	if idx == -1 {
		return abandonManifestRewrite{Rows: m.Reviews}, nil
	}

	oldRows := append([]manifest.ManifestRow(nil), m.Reviews...)
	wasTop := idx == len(m.Reviews)-1
	var oldAbsorberRow *manifestRowWithBase
	if !wasTop {
		row := rowWithBase(oldRows, idx+1)
		oldAbsorberRow = &row
	}
	m.Reviews = append(m.Reviews[:idx], m.Reviews[idx+1:]...)
	if len(m.Reviews) == 0 {
		m.BranchTip = ""
	} else if wasTop {
		m.BranchTip = m.Reviews[len(m.Reviews)-1].TipSHA
	}
	var absorbed *gitserver.PatchsetAllocated
	var absorbedPS *store.Patchset
	if oldAbsorberRow != nil {
		newAbsorberRow := rowWithBase(m.Reviews, idx)
		ps, err := buildServerPatchset(ctx, h, bare, newAbsorberRow, *oldAbsorberRow, store.PatchsetKindForcePush,
			reviewpolicy.AbandonAbsorbPushIDPrefix+reviewID, actorULID, now)
		if err != nil {
			return abandonManifestRewrite{}, err
		}
		absorbedPS = &ps
		absorbed = &gitserver.PatchsetAllocated{
			ReviewID: newAbsorberRow.ReviewID,
			Num:      ps.Num,
			Kind:     ps.Kind,
		}
	}
	nextBody, err := manifest.MarshalBlob(m)
	if err != nil {
		return abandonManifestRewrite{}, err
	}
	nextBlob, err := refs.HashObject(ctx, bare, nextBody)
	if err != nil {
		return abandonManifestRewrite{}, err
	}
	// The abandoned review was the top of the stack: its slice's commits leave
	// the branch, so refs/heads/<branch> must move down to the new branch_tip
	// in the same repolock'd operation. The push hook enforces
	// manifest.branch_tip == refs/heads/<branch> on every push; rewriting only
	// the manifest left the server self-inconsistent and every later push was
	// rejected with "manifest branch_tip != actual branch tip" (issue #242).
	// The CAS against the old tip refuses when the ref isn't where the
	// manifest says (a receive-pack ref write landing in the repolock lag
	// window, or pre-existing damage) — moving it from an unexpected value
	// could discard a push the manifest never saw. Abandoning the ONLY review
	// (branch_tip becomes "") deliberately leaves the ref alone: there is no
	// lower tip to move to, and the empty-manifest state is already handled by
	// the whole-stack-done paths.
	movedRef := false
	if wasTop && m.BranchTip != "" && m.BranchTip != oldTip {
		if err := landing.UpdateRefCAS(ctx, bare, refs.StackTipRef(branch), m.BranchTip, oldTip); err != nil {
			// update-ref cannot distinguish a lost CAS from an infra failure,
			// so both map to the retriable 409 — but the underlying error must
			// not vanish with them: on an infra failure the advised sync finds
			// nothing wrong and the retry loops with no diagnosable cause.
			log.WarnContext(ctx, "abandon: branch ref CAS refused",
				"branch", branch, "expected", oldTip, "target", m.BranchTip, "err", err)
			return abandonManifestRewrite{}, errBranchRefDiverged
		}
		movedRef = true
	}
	// socket.RewriteManifestRef also drops the pre-receive gate's record for
	// the branch, so the next client push (e.g. an autostack --reset re-push)
	// validates against the on-disk ref instead of being rejected with a bogus
	// "manifest moved".
	//
	// The manifest is recorded only after the absorbed patchset below
	// (rule 7's exception): recording it first and dying before the
	// patchset would leave the records behind a manifest they claim to
	// reflect, and that patchset lost; recording after leaves the branch
	// owing a catch-up, which writes it.
	if err := socket.RewriteManifestRefUnrecorded(ctx, bare, branch, nextBlob, oldBlob); err != nil {
		if movedRef {
			// Best-effort rollback so a manifest-contention failure doesn't
			// leave the ref moved against the still-old manifest.
			if rerr := landing.UpdateRefCAS(ctx, bare, refs.StackTipRef(branch), oldTip, m.BranchTip); rerr != nil {
				log.WarnContext(ctx, "abandon: branch ref rollback failed; ref moved but manifest rewrite refused",
					"branch", branch, "moved_to", m.BranchTip, "err", rerr)
			}
		}
		return abandonManifestRewrite{}, err
	}
	if absorbed != nil && absorbedPS != nil {
		if err := commitServerPatchset(ctx, bare, h, absorbed.ReviewID, *absorbedPS); err != nil {
			return abandonManifestRewrite{}, err
		}
	}
	socket.RecordServerManifest(ctx, h, bare, branch, oldBlob, nextBlob)
	out := abandonManifestRewrite{Rows: m.Reviews, AbsorbedPatchset: absorbed}
	if movedRef {
		out.BranchRefMoved = true
		out.OldBranchTip = oldTip
		out.NewBranchTip = m.BranchTip
	}
	return out, nil
}

type manifestRowWithBase struct {
	ReviewID string
	TipSHA   string
	BaseSHA  string
}

func rowWithBase(rows []manifest.ManifestRow, idx int) manifestRowWithBase {
	row := rows[idx]
	base := ""
	if idx > 0 {
		base = rows[idx-1].TipSHA
	}
	return manifestRowWithBase{
		ReviewID: row.ReviewID,
		TipSHA:   row.TipSHA,
		BaseSHA:  base,
	}
}

func commitServerPatchset(ctx context.Context, bare string, h *store.Handle, reviewID string, ps store.Patchset) error {
	if err := socket.AppendServerPatchset(ctx, h, reviewID, ps); err != nil {
		return err
	}
	return store.WritePatchsetPin(ctx, bare, reviewID, ps.Num, ps.TipSHA)
}

func buildServerPatchset(ctx context.Context, h *store.Handle, bare string, newRow, oldRow manifestRowWithBase, kind, pushID, actorULID string, now time.Time) (store.Patchset, error) {
	existing, _, err := h.LoadReview(ctx, newRow.ReviewID)
	if err != nil {
		return store.Patchset{}, err
	}
	tipTree, err := refs.GitOut(ctx, bare, "rev-parse", newRow.TipSHA+"^{tree}")
	if err != nil {
		return store.Patchset{}, fmt.Errorf("tree(tip): %w", err)
	}
	baseTree := ""
	if newRow.BaseSHA != "" {
		baseTree, err = refs.GitOut(ctx, bare, "rev-parse", newRow.BaseSHA+"^{tree}")
		if err != nil {
			return store.Patchset{}, fmt.Errorf("tree(base): %w", err)
		}
	}
	commitBase := newRow.BaseSHA
	if commitBase == "" {
		baseBranch := existing.BaseBranch
		if baseBranch == "" {
			baseBranch = "main"
		}
		commitBase, err = refs.GitOut(ctx, bare, "merge-base", newRow.TipSHA, "refs/heads/"+baseBranch)
		if err != nil {
			return store.Patchset{}, fmt.Errorf("resolve bottom base: %w", err)
		}
	}
	revList, err := refs.GitOut(ctx, bare, "rev-list", commitBase+".."+newRow.TipSHA)
	if err != nil {
		return store.Patchset{}, fmt.Errorf("rev-list slice: %w", err)
	}
	commitSHAs := refs.ReverseLines(refs.SplitLines(strings.TrimSpace(revList)))

	num := 1
	predecessor := ""
	for _, p := range existing.Patchsets {
		if p.Num >= num {
			num = p.Num + 1
			predecessor = fmt.Sprintf("%s/%d", newRow.ReviewID, p.Num)
		}
	}
	pushedBy := actorULID
	if !ulid.Valid(pushedBy) {
		pushedBy = refs.SystemULID
	}
	return store.Patchset{
		Num:          num,
		Kind:         kind,
		TipSHA:       newRow.TipSHA,
		TipTreeSHA:   tipTree,
		BaseSHA:      newRow.BaseSHA,
		BaseTreeSHA:  baseTree,
		CommitSHAs:   commitSHAs,
		OldTipSHA:    oldRow.TipSHA,
		Predecessor:  predecessor,
		BranchPushID: pushID,
		CreatedAt:    now.Format(time.RFC3339),
		PushedByULID: pushedBy,
	}, nil
}

// renumberOpenManifestReviews numbers the branch's open reviews 1..n in
// manifest order. The manifest keeps landed rows after a partial land, so
// positions count open reviews only: numbering by row index left the stack
// at 6, 7, 8 after five reviews landed, which the land gates refuse as
// non-contiguous.
func renumberOpenManifestReviews(ctx context.Context, h *store.Handle, rows []manifest.ManifestRow) error {
	position := 0
	for _, row := range rows {
		if err := store.Mutate(ctx, h, row.ReviewID, func(rec *store.Review) error {
			if rec.Status == store.StatusOpen {
				position++
				rec.PositionInStack = position
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
