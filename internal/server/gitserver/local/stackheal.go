package local

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The repairs below keep a stack in step after the server itself moved its
// review tips (a land restacking the reviews above it, a server rebase of
// the top review), where no client push brings the branch ref and the
// manifest along. Every caller holds the repo lock and its operation's
// handle on the repo's review data, which the records go through.

// serverPushIDPrefix marks the patchsets the server appends itself (land
// restack "server-land-", server rebase "server-rebase-", abandon absorb
// "server-abandon-"), as opposed to a client push's "P<n>".
const serverPushIDPrefix = "server-"

// advanceLandedBranch moves refs/heads/<branch> onto the stack's rebased top
// after a partial land. The land rebases the reviews above the landed prefix
// onto the new main and records the new tips, but used to move only main, so
// the branch (and its GitHub mirror) stayed on the pre-land commits: CI never
// ran on the rebased top and its review read "checks not reported" forever.
//
// It acts only when the top open review's latest patchset is that land
// rebase and the branch still sits on the tip it replaced, so a branch with
// newer pushes or uncovered commits is left alone. A land calls it after
// committing, and before planning so a stack stuck by an older land heals.
// It returns the move it made, for the caller to publish, or nil. Failures
// are logged, not returned: the land itself is already committed or not yet
// started.
func advanceLandedBranch(ctx context.Context, h *store.Handle, bare, repoQual, branch string) *gitserver.BranchMove {
	open, _, err := store.OpenStack(ctx, h, bare, repoQual, branch)
	if err != nil {
		return nil
	}
	return advanceLandedBranchOf(ctx, bare, branch, open)
}

// advanceLandedBranchOf is advanceLandedBranch over the branch's open
// stack as the caller read it (store.OpenStack).
func advanceLandedBranchOf(ctx context.Context, bare, branch string, open []*store.Review) *gitserver.BranchMove {
	if len(open) == 0 {
		return nil
	}
	top := open[len(open)-1]
	if len(top.Patchsets) == 0 {
		return nil
	}
	ps := top.Patchsets[len(top.Patchsets)-1]
	if ps.BranchPushID != landing.LandRestackPushID(top.ReviewID) || ps.OldTipSHA == "" || ps.TipSHA == ps.OldTipSHA {
		return nil
	}
	ref := refs.StackTipRef(branch)
	cur, err := refs.ReadTip(ctx, bare, ref)
	if err != nil {
		if !errors.Is(err, refs.ErrNoSuchRef) {
			log.WarnContext(ctx, "land: read branch ref", "branch", branch, "err", err)
		}
		return nil
	}
	if cur != ps.OldTipSHA {
		return nil
	}
	if err := landing.UpdateRefCAS(ctx, bare, ref, ps.TipSHA, ps.OldTipSHA); err != nil {
		log.WarnContext(ctx, "land: advance branch to restacked top", "branch", branch, "review_id", top.ReviewID, "err", err)
		return nil
	}
	return &gitserver.BranchMove{Branch: branch, Old: ps.OldTipSHA, New: ps.TipSHA}
}

// healServerMovedStack brings a stack that a server-side write left behind
// back into agreement before an operation that trusts the manifest (an
// abandon): it advances the branch onto a land-restacked top (a land from
// before advanceLandedBranch existed), publishing that move for the
// mirror, and then syncs the manifest to the records. Both steps are
// no-ops on a consistent stack; failures are logged, and the operation
// then runs on the state as found.
func (st *Stacks) healServerMovedStack(ctx context.Context, repo gitserver.RepoID, h *store.Handle, bare, repoQual, branch string) {
	if mv := advanceLandedBranch(ctx, h, bare, repoQual, branch); mv != nil {
		st.publishMoves(ctx, h, repo, gitserver.CauseRepair, "", []gitserver.BranchMove{*mv})
	}
	syncManifestAfterServerMove(ctx, h, bare, branch)
}

// syncManifestAfterServerMove runs syncManifestToStore and logs a failure: the
// server-side write it follows (a land, a rebase) has already committed, so a
// failed manifest rewrite must not fail it. The author's next gs push, or the
// next land or abandon on the branch, rewrites the manifest.
func syncManifestAfterServerMove(ctx context.Context, h *store.Handle, bare, branch string) {
	if _, err := syncManifestToStore(ctx, h, bare, branch); err != nil {
		log.WarnContext(ctx, "sync manifest to review records", "branch", branch, "err", err)
	}
}

// syncManifestToStore rewrites branch's stored manifest to the canonical view
// of the review records (store.CanonicalManifest) after a server-side write
// moved review tips and the branch ref without a client push: a partial land
// (issue #295) or a server rebase of the top review. Before this the manifest
// kept the pre-move branch_tip, tips, and landed rows until the author's next
// gs push, so an abandon of the top was refused as branch_ref_diverged, an
// abandon mid-stack built its absorb patchset from the pre-land commits, and
// the recovery push recorded a spurious "revised" patchset (and withdrew the
// LGTM) on the new bottom review. After the rewrite the manifest is exactly
// what gs sync hands the client, so the client's next push is a no-op.
//
// It rewrites only when the difference is one the server itself produced and
// the result is a manifest the push hook would accept:
//
//   - every open row keeps its relative order (server writes never reorder);
//   - every row whose tip changed has a server-appended latest patchset, so
//     a client push still being recorded (manifest ahead of the records) is
//     never rolled back;
//   - each tip is an ancestor of the next, and the top tip is where
//     refs/heads/<branch> is (a land that flagged an upper needs_rebase
//     leaves the stack disconnected: the author's rebase + push fixes it).
//
// A whole-landed stack (no open row) is left alone: gs cleanup reads its
// rows. The stack-fixes autoclose does not depend on landed rows surviving:
// each landed review records the open reviews above it (Review.UppersAtLand)
// and the autoclose unions them into the stack's landed set. Skips return
// (false, nil) and are logged at debug; an error is an infra failure. The
// rewrite goes through socket.RewriteManifestRef, which also refuses
// (ErrManifestContention) while a push to the branch is in flight.
func syncManifestToStore(ctx context.Context, h *store.Handle, bare, branch string) (bool, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return false, err
	}
	oldBlob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", oldBlob)
	if err != nil {
		return false, fmt.Errorf("read manifest %s: %w", oldBlob, err)
	}
	stored, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return false, err
	}
	canon, recs, err := store.CanonicalManifest(ctx, h, stored)
	if err != nil {
		return false, err
	}
	if canon == nil || sameStack(stored, canon) {
		return false, nil
	}
	if reason, err := manifestSyncBlocker(ctx, bare, branch, stored, canon, recs); err != nil || reason != "" {
		if reason != "" {
			log.DebugContext(ctx, "manifest sync skipped", "branch", branch, "reason", reason)
		}
		return false, err
	}
	next, err := manifest.MarshalBlob(canon)
	if err != nil {
		return false, err
	}
	nextBlob, err := refs.HashObject(ctx, bare, next)
	if err != nil {
		return false, err
	}
	if err := socket.RewriteManifestRef(ctx, h, bare, branch, nextBlob, oldBlob); err != nil {
		return false, err
	}
	return true, nil
}

// sameStack reports whether two manifests describe the same stack: rows and
// branch_tip. Transient resolves are ignored, so a manifest that differs from
// its canonical form only by already-consumed resolves is not rewritten.
func sameStack(a, b *manifest.Manifest) bool {
	if a.BranchTip != b.BranchTip || len(a.Reviews) != len(b.Reviews) {
		return false
	}
	for i := range a.Reviews {
		if a.Reviews[i] != b.Reviews[i] {
			return false
		}
	}
	return true
}

// manifestSyncBlocker returns why canon must not replace stored (see
// syncManifestToStore), or "" when it may.
func manifestSyncBlocker(ctx context.Context, bare, branch string, stored, canon *manifest.Manifest, recs []*store.Review) (string, error) {
	byID := make(map[string]*store.Review, len(recs))
	for _, r := range recs {
		byID[r.ReviewID] = r
	}
	storedTip := make(map[string]string, len(stored.Reviews))
	var storedOrder []string
	for _, row := range stored.Reviews {
		storedTip[row.ReviewID] = row.TipSHA
		if r := byID[row.ReviewID]; r != nil && r.Status == store.StatusOpen {
			storedOrder = append(storedOrder, row.ReviewID)
		}
	}
	for i, row := range canon.Reviews {
		if storedOrder[i] != row.ReviewID {
			return "open reviews reordered", nil
		}
		if row.TipSHA == storedTip[row.ReviewID] {
			continue
		}
		r := byID[row.ReviewID]
		ps := r.Patchsets[len(r.Patchsets)-1] // tip changed, so a patchset exists
		if !strings.HasPrefix(ps.BranchPushID, serverPushIDPrefix) {
			return row.ReviewID + " tip moved by a push the manifest has not caught up with", nil
		}
	}
	for i := 1; i < len(canon.Reviews); i++ {
		ok, err := landing.GitIsAncestor(ctx, bare, canon.Reviews[i-1].TipSHA, canon.Reviews[i].TipSHA)
		if err != nil {
			return "", err
		}
		if !ok {
			return canon.Reviews[i].ReviewID + " is not stacked on " + canon.Reviews[i-1].ReviewID, nil
		}
	}
	cur, err := refs.ReadTip(ctx, bare, refs.StackTipRef(branch))
	if errors.Is(err, refs.ErrNoSuchRef) {
		return "branch ref absent", nil
	}
	if err != nil {
		return "", err
	}
	if cur != canon.BranchTip {
		return "branch ref is not at the top review's tip", nil
	}
	return "", nil
}

// readManifest reads and parses branch's manifest blob, returning it with
// the blob id; a branch without a manifest ref is (nil, "", nil).
func readManifest(ctx context.Context, bare, branch string) (*manifest.Manifest, string, error) {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, "", err
	}
	blob, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		return nil, "", err
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return nil, "", err
	}
	return m, blob, nil
}

// manifestRows returns the ids among ids that hold a row in the branch's
// manifest, in the order given: the reviews a land or abandon may count as
// completing the current stack. Callers read it before their own manifest
// rewrite. It returns nil when the branch has no manifest or the read fails
// (the autoclose then relies on the manifest rows alone).
func manifestRows(ctx context.Context, bare, branch string, ids ...string) []string {
	m, _, err := readManifest(ctx, bare, branch)
	if err != nil {
		log.WarnContext(ctx, "stack fixes: read manifest rows", "branch", branch, "err", err)
		return nil
	}
	if m == nil {
		return nil
	}
	var out []string
	for _, id := range ids {
		for _, row := range m.Reviews {
			if row.ReviewID == id {
				out = append(out, id)
				break
			}
		}
	}
	return out
}
