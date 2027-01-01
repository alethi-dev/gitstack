package socket

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Push-state reconciliation repairs what a push that never landed can
// leave behind: a patchset pin at an object the server never received, and
// a patchset row for that pin. Pre-receive no longer writes anything
// durable, so a killed push writes none of these: this is the belt to those
// braces, and the only thing that heals repositories damaged before that
// change.
//
// Three callers, three scopes:
//
//   - the receive-pack advertise (httpapi.handleInfoRefs) runs the repo-wide
//     form before git starts, because receive-pack's connectivity check
//     walks every ref and refuses the whole push on one dangling pin,
//     before any hook could repair it;
//   - the pre-receive hook runs the branch form for the pushed branch, under
//     the repo lock it already holds;
//   - the reconcile poll runs the repo-wide form on its cadence.

// ReconcileReport is what one reconcile pass repaired.
type ReconcileReport struct {
	// Repaired names the pins deleted and the rows dropped.
	Repaired store.RepairReport
}

// Empty reports that the pass found nothing to repair.
func (r *ReconcileReport) Empty() bool {
	return r == nil || (len(r.Repaired.Refs)+len(r.Repaired.Rows)+len(r.Repaired.Followed) == 0)
}

// ReconcileRepoPushState repairs dangling patchsets on every review in
// repo. It takes the
// repository's write lock itself, then opens its review data handle.
func ReconcileRepoPushState(ctx context.Context, repo store.Repo) (_ *ReconcileReport, err error) {
	wl, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID, Bare: repo.Bare})
	if err != nil {
		return nil, err
	}
	defer func() {
		if endErr := wl.End(context.WithoutCancel(ctx)); endErr != nil && err == nil {
			err = endErr
		}
	}()
	return ReconcileRepoPushStateIn(ctx, wl, repo.ID)
}

// ReconcileRepoPushState in a write the caller holds on the repo whose id
// is repoID: the receive-pack advertise under the storage core, which
// takes the repo's write when PushStateToRepair found something, and
// repairs and advertises in the same one rather than taking the lease
// twice. The caller ends wl.
func ReconcileRepoPushStateIn(ctx context.Context, wl repolock.Write, repoID string) (*ReconcileReport, error) {
	repo := store.Repo{ID: repoID, Bare: wl.Dir()}
	ctx = wl.Context(ctx)
	bare := repo.Bare
	h, err := store.Open(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	rep, err := reconcilePushState(ctx, h, bare, nil)
	if err != nil {
		return nil, err
	}
	logRepaired(ctx, bare, "", rep)
	return rep, nil
}

// PushStateToRepair reports whether ReconcileRepoPushStateIn would find
// anything to repair in the repo whose id is repoID and whose folder (or
// cache) is bare: a dangling patchset pin. It writes nothing, so the receive-pack advertise under the storage core
// asks it in a read view and takes the repo's lease only when it finds
// one; the repair then looks again under the lease.
func PushStateToRepair(ctx context.Context, repoID, bare string) (bool, error) {
	h, err := store.Open(ctx, store.Repo{ID: repoID, Bare: bare})
	if err != nil {
		return false, err
	}
	defer h.Close()
	found, err := store.FindDanglingPatchsets(ctx, h, bare, nil)
	if err != nil {
		return false, fmt.Errorf("scan dangling patchsets: %w", err)
	}
	return len(found) > 0, nil
}

// ReconcileBranchPushState repairs dangling patchsets on the reviews the
// branch's manifest names. The caller holds the repo's write lock
// (repolock.Acquire, bare its Dir) and h, its handle on the repo's review
// data; pre-receive calls this for the pushed branch before it validates
// the push.
func ReconcileBranchPushState(ctx context.Context, h *store.Handle, bare, branch string) (*ReconcileReport, error) {
	ids, err := manifestReviewIDs(ctx, bare, branch)
	if err != nil {
		return nil, err
	}
	rep := &ReconcileReport{}
	if len(ids) > 0 {
		rep, err = reconcilePushState(ctx, h, bare, ids)
		if err != nil {
			return nil, err
		}
	}
	logRepaired(ctx, bare, branch, rep)
	return rep, nil
}

func reconcilePushState(ctx context.Context, h *store.Handle, bare string, reviewIDs []string) (*ReconcileReport, error) {
	found, err := store.FindDanglingPatchsets(ctx, h, bare, reviewIDs)
	if err != nil {
		return nil, fmt.Errorf("scan dangling patchsets: %w", err)
	}
	rep := &ReconcileReport{}
	if len(found) == 0 {
		return rep, nil
	}
	repaired, err := store.RepairDanglingPatchsets(ctx, h, bare, found, false)
	if err != nil {
		return nil, fmt.Errorf("repair dangling patchsets: %w", err)
	}
	rep.Repaired = *repaired
	return rep, nil
}

// manifestReviewIDs reads the review ids on branch's manifest ref; none when
// the branch has no manifest.
func manifestReviewIDs(ctx context.Context, bare, branch string) ([]string, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, err
	}
	blob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	body, err := catBlobEnv(ctx, bare, nil, blob)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", branch, err)
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", branch, err)
	}
	ids := make([]string, 0, len(m.Reviews))
	for _, r := range m.Reviews {
		ids = append(ids, r.ReviewID)
	}
	return ids, nil
}

// logRepaired writes the one warn line per repaired repo that makes repairs
// visible in the log (and PostHog): which reviews, how many pins and rows.
func logRepaired(ctx context.Context, bare, branch string, rep *ReconcileReport) {
	if rep.Empty() {
		return
	}
	log.WarnContext(ctx, "repaired push state left by a push that never landed",
		"repo", bare, "branch", branch,
		"reviews", rep.Repaired.ReviewIDs(),
		"pins_deleted", len(rep.Repaired.Refs), "rows_dropped", len(rep.Repaired.Rows), "followed_a_rewrite", len(rep.Repaired.Followed))
}
