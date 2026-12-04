package syncop

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// partialRebase is a stack the server rebased only part way: a server-side
// gs review rebase --stack rebased the reviews up to row k cleanly and
// stopped at the conflicting review above them. The manifest then carries
// the server's rebased tips for rows 0..k, which are not on the local
// branch, while the rows above still sit on the old commits.
type partialRebase struct {
	k       int    // the highest row the server rebased
	oldBase string // row k's tip before the server rebased it, on the branch
}

// detectPartialRebase recognizes a partialRebase in the manifest for branch.
// ok is false when the stack is not in that shape (every row on the branch,
// or a server row above a local one); the normal restack handles it then.
// An error means the shape was recognized but cannot be replayed.
func detectPartialRebase(ctx context.Context, workdir, branch string, m *manifest.Manifest, reviews branchReviewsFunc) (partialRebase, bool, error) {
	var none partialRebase
	if m == nil || len(m.Reviews) < 2 || reviews == nil {
		return none, false, nil
	}
	branchTip, err := trunk.RevParse(ctx, workdir, "refs/heads/"+branch)
	if err != nil || branchTip != m.BranchTip {
		return none, false, nil
	}
	k, seenOn := -1, false
	for i, r := range m.Reviews {
		if isAncestor(ctx, workdir, r.TipSHA, branchTip) {
			seenOn = true
			continue
		}
		if seenOn {
			return none, false, nil // a server row above a local one: some other drift
		}
		k = i
	}
	if k < 0 || k == len(m.Reviews)-1 {
		return none, false, nil
	}

	list, err := reviews(ctx)
	if err != nil {
		return none, false, fmt.Errorf("list the branch's reviews: %w", err)
	}
	server := m.Reviews[k]
	var tips []string // row k's patchset tips, newest first
	latest := 0
	for _, r := range list {
		if r.ReviewID != server.ReviewID {
			continue
		}
		for i := len(r.Patchsets) - 1; i >= 0; i-- {
			tips = append(tips, r.Patchsets[i].TipSHA)
			latest = max(latest, r.Patchsets[i].Num)
		}
	}
	if !objectExists(ctx, workdir, server.TipSHA) && latest > 0 {
		_ = gitFetchRef(ctx, workdir, fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/%d", server.ReviewID, latest))
	}
	if !objectExists(ctx, workdir, server.TipSHA) {
		return none, true, fmt.Errorf("the server rebased %s to %s, which could not be fetched", server.ReviewID, shortSHA(server.TipSHA))
	}
	for i := 0; i < k; i++ {
		if !isAncestor(ctx, workdir, m.Reviews[i].TipSHA, m.Reviews[i+1].TipSHA) {
			return none, false, nil
		}
	}
	// Row k's tip before the server rebase is the newest of its earlier
	// patchset tips that the review above it is built on.
	upper := m.Reviews[k+1].TipSHA
	for _, tip := range tips {
		if tip != "" && tip != server.TipSHA && isAncestor(ctx, workdir, tip, upper) {
			return partialRebase{k: k, oldBase: tip}, true, nil
		}
	}
	return none, true, fmt.Errorf("the server rebased %s, but none of its earlier versions is under %s on this branch", server.ReviewID, m.Reviews[k+1].ReviewID)
}

// partialRestackStep finishes a partial server rebase locally: it replays
// the reviews above the highest server-rebased one onto its server tip,
// pausing on a conflict like any sync restack (gs sync --continue / --abort),
// and pushes. handled is false when the stack is not in that shape, so the
// caller runs the normal restack. snapshot is the manifest as it was before
// the sync, which gs sync --abort puts back.
func partialRestackStep(ctx context.Context, workdir string, manifestOnly bool, reviews branchReviewsFunc, snapshot []byte, pushFn restackPushFn) (string, bool, error) {
	if manifestOnly {
		return "", false, nil
	}
	branch, err := headBranch(ctx, workdir)
	if err != nil {
		return "", false, nil
	}
	m, err := manifest.LoadForBranch(workdir, branch)
	if err != nil {
		return "", false, nil
	}
	pr, ok, err := detectPartialRebase(ctx, workdir, branch, m, reviews)
	if !ok {
		return "", false, nil
	}
	server := m.Reviews[pr.k].ReviewID
	if err != nil {
		return "", true, repostate.RecoveryErr(err.Error(), "gs review rebase --stack --onto <base>   (then gs sync)")
	}
	if dirty, _ := isDirty(ctx, workdir); dirty {
		return "", true, repostate.RecoveryErr("you have uncommitted changes", "commit or stash, then gs sync")
	}
	res, err := commitop.RestackUppers(ctx, workdir, pr.k, pr.oldBase, snapshot)
	if err != nil {
		if errors.Is(err, commitop.ErrRebaseConflict) {
			return "", true, repostate.RecoveryErr(
				"replaying the stack onto the server's rebased "+server+" hit a conflict",
				"resolve, gs add <files>, then gs sync --continue   (or 'gs sync --abort' to discard)")
		}
		return "", true, err
	}
	pres, err := pushFn(ctx, workdir)
	if err != nil {
		return "", true, repostate.RecoveryErr(
			fmt.Sprintf("the stack was replayed onto the server's rebased %s locally, but pushing failed: %v", server, err),
			"gs push")
	}
	msg := fmt.Sprintf("rebased %s onto the server's rebased %s\n", strings.Join(res.Rebased, " "), server)
	if pres != nil {
		msg += pres.ResolveOutcomeLines()
	}
	return msg, true, nil
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
