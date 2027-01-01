package commitop

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// RestackOnto rebases the current branch's whole stack onto newBase and remaps
// each review's tip in the local manifest. It is the engine behind `gs sync`'s
// "base moved" path, reusing the same git-rebase + gsstate recovery machinery
// as commit/amend. The caller MUST have verified the working tree is clean.
//
// Outcomes:
//   - no reviews, or base has not moved past the stack → Result with empty
//     Rebased (no-op);
//   - clean replay → tips remapped, pending-force recorded, Rebased = ids;
//   - conflict → persists an OpSyncRestack gsstate marker and returns
//     ErrRebaseConflict (resume with Continue, unwind with Abort);
//   - a commit drops as empty on the new base (its change already landed) →
//     unwinds the rebase and returns a RecoveryErr pointing at per-review
//     rebase, rather than corrupt the positional tip remap.
//
// The stack's own commits are the ones above its fork point: the merge-base
// with newBase, or with any of forkRefs when that is closer (a descendant).
// A stack that lands into a release branch passes the default branch here:
// one still built on the default branch (just retargeted) forks from it, and
// replaying from the release fork point would copy every default-branch
// commit since the release was cut onto the release branch.
func RestackOnto(ctx context.Context, workdir, newBase string, forkRefs ...string) (*Result, error) {
	attached, branchName := headBranch(ctx, workdir)
	if !attached {
		return nil, repostate.RecoveryErr("not on a branch; nothing to restack", "gs checkout R<n>")
	}
	m, err := manifest.LoadForBranch(workdir, branchName)
	if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return nil, err
	}
	if m == nil || len(m.Reviews) == 0 {
		return &Result{BranchName: branchName, WasAttached: true}, nil
	}

	branchTip, err := gitexec.Output(ctx, workdir, "rev-parse", "refs/heads/"+branchName)
	if err != nil {
		return nil, err
	}
	oldBase, err := trunk.ForkPoint(ctx, workdir, branchTip, newBase, forkRefs...)
	if err != nil {
		return nil, err
	}
	if oldBase == newBase {
		// The stack already sits on newBase (or a descendant): nothing to do.
		return &Result{BranchTip: branchTip, BranchName: branchName, WasAttached: true}, nil
	}

	// Capture, per review, how many commits sit above its tip on the branch.
	// A rebase that preserves commit count/order keeps this stable, so the new
	// tip for each review is branch_tip~<commits_above> (RemapManifestTips).
	commitsAbove, err := CommitsAbove(ctx, workdir, m, branchTip)
	if err != nil {
		return nil, err
	}
	oldCount, err := commitsBetween(ctx, workdir, oldBase, branchTip)
	if err != nil {
		return nil, err
	}
	snapshotBody, _ := manifest.MarshalBlob(m)

	newTip, err := replayStack(ctx, workdir, m, branchName, branchTip, oldBase, newBase, commitsAbove, oldCount, snapshotBody, "on the new base")
	if errors.Is(err, ErrRebaseConflict) {
		return &Result{BranchName: branchName, WasAttached: true}, err
	}
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(m.Reviews))
	for _, r := range m.Reviews {
		ids = append(ids, r.ReviewID)
	}
	return &Result{BranchTip: newTip, BranchName: branchName, WasAttached: true, Rebased: ids}, nil
}

// MoveOnto replays the current branch's commits above oldBase, one of its own
// commits, onto newBase, and moves every review along by its place in the
// branch, those at or below oldBase included. gs sync uses it when a history
// rewrite made newBase of oldBase: the commits below keep their number and
// order, so places still match. Unlike RestackOnto it also moves a branch
// with no reviews. The outcomes are RestackOnto's.
func MoveOnto(ctx context.Context, workdir, oldBase, newBase string) (*Result, error) {
	attached, branchName := headBranch(ctx, workdir)
	if !attached {
		return nil, repostate.RecoveryErr("not on a branch; nothing to move", "gs checkout R<n>")
	}
	m, err := manifest.LoadForBranch(workdir, branchName)
	if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return nil, err
	}
	branchTip, err := gitexec.Output(ctx, workdir, "rev-parse", "refs/heads/"+branchName)
	if err != nil {
		return nil, err
	}
	commitsAbove, err := CommitsAbove(ctx, workdir, m, branchTip)
	if err != nil {
		return nil, err
	}
	count, err := commitsBetween(ctx, workdir, oldBase, branchTip)
	if err != nil {
		return nil, err
	}
	var snapshot []byte
	if m != nil {
		snapshot, _ = manifest.MarshalBlob(m)
	}
	newTip, err := replayStack(ctx, workdir, m, branchName, branchTip, oldBase, newBase, commitsAbove, count, snapshot, "on the rewritten history")
	if errors.Is(err, ErrRebaseConflict) {
		return &Result{BranchName: branchName, WasAttached: true}, err
	}
	if err != nil {
		return nil, err
	}
	return &Result{BranchTip: newTip, BranchName: branchName, WasAttached: true}, nil
}

// RestackUppers finishes a stack the server rebased only part way (a
// server-side gs review rebase --stack whose lower reviews rebased cleanly
// and whose review above them conflicted): the manifest's rows 0..k carry
// the server's rebased tips, which are not on the local branch, while the
// rows above still sit on the old commits, starting after oldBase (row k's
// tip before the server rebased it). It replays oldBase..branch onto row
// k's server tip and remaps only the rows above k; rows 0..k keep the
// server's tips.
//
// The outcomes match RestackOnto: a clean replay remaps and records
// pending-force; a conflict persists an OpSyncRestack marker (resume with
// Continue, which remaps the same rows; Abort restores snapshot, or the
// manifest as found when snapshot is nil, and puts the branch back) and
// returns ErrRebaseConflict.
func RestackUppers(ctx context.Context, workdir string, k int, oldBase string, snapshot []byte) (*Result, error) {
	attached, branchName := headBranch(ctx, workdir)
	if !attached {
		return nil, repostate.RecoveryErr("not on a branch; nothing to restack", "gs checkout R<n>")
	}
	m, err := manifest.LoadForBranch(workdir, branchName)
	if err != nil {
		return nil, err
	}
	if k < 0 || k >= len(m.Reviews)-1 {
		return nil, fmt.Errorf("restack uppers: row %d is not below the top of a %d-review stack", k, len(m.Reviews))
	}
	newBase := m.Reviews[k].TipSHA
	branchTip, err := gitexec.Output(ctx, workdir, "rev-parse", "refs/heads/"+branchName)
	if err != nil {
		return nil, err
	}
	// Only the rows above k move; RemapManifestTips leaves the others alone.
	commitsAbove := map[string]int{}
	for _, r := range m.Reviews[k+1:] {
		n, err := commitsBetween(ctx, workdir, r.TipSHA, branchTip)
		if err != nil {
			return nil, fmt.Errorf("count commits above %s: %w", r.ReviewID, err)
		}
		commitsAbove[r.ReviewID] = n
	}
	oldCount, err := commitsBetween(ctx, workdir, oldBase, branchTip)
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		snapshot, _ = manifest.MarshalBlob(m)
	}

	newTip, err := replayStack(ctx, workdir, m, branchName, branchTip, oldBase, newBase, commitsAbove, oldCount, snapshot,
		fmt.Sprintf("on the server's rebased %s", m.Reviews[k].ReviewID))
	if errors.Is(err, ErrRebaseConflict) {
		return &Result{BranchName: branchName, WasAttached: true}, err
	}
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(m.Reviews)-k-1)
	for _, r := range m.Reviews[k+1:] {
		ids = append(ids, r.ReviewID)
	}
	return &Result{BranchTip: newTip, BranchName: branchName, WasAttached: true, Rebased: ids}, nil
}

// replayStack replays oldBase..branchName onto newBase and remaps the manifest
// rows named in commitsAbove, the shared tail of RestackOnto and
// RestackUppers. On a conflict it persists an OpSyncRestack marker carrying
// snapshot and returns ErrRebaseConflict. A replay that drops commits is
// unwound to branchTip and reported as a RecoveryErr naming droppedOn. On
// success it saves the remapped manifest, records pending-force and returns
// the new branch tip.
func replayStack(ctx context.Context, workdir string, m *manifest.Manifest, branchName, branchTip, oldBase, newBase string, commitsAbove map[string]int, oldCount int, snapshot []byte, droppedOn string) (string, error) {
	// Clear the index/worktree so `git rebase` won't refuse (the caller already
	// guaranteed a clean tree; this mirrors runOp's belt-and-suspenders reset).
	if err := gitexec.RunNoHooks(ctx, workdir, "reset", "--hard", "HEAD"); err != nil {
		return "", err
	}
	// --empty=keep preserves commits that become empty on the new base (a stack
	// change that already landed upstream): keeping them as empty commits keeps
	// the commit count stable, so the positional tip remap below (and on
	// --continue) stays correct instead of silently mapping to the wrong SHA.
	if err := gitRunRebase(ctx, workdir, "--empty=keep", "--onto", newBase, oldBase, branchName); err != nil {
		_ = gsstate.Write(workdir, &gsstate.State{
			Kind:          gsstate.KindRebaseInProgress,
			Operation:     gsstate.OpSyncRestack,
			Manifest:      &gsstate.ManifestSnapshot{Body: snapshot},
			BranchName:    branchName,
			WasAttached:   true,
			CommitsAbove:  commitsAbove,
			Onto:          newBase,
			Replayed:      oldCount,
			OrigBranchTip: branchTip,
		})
		return "", ErrRebaseConflict
	}

	newTip, err := gitexec.Output(ctx, workdir, "rev-parse", "refs/heads/"+branchName)
	if err != nil {
		return "", err
	}
	newCount, err := commitsBetween(ctx, workdir, newBase, newTip)
	if err != nil {
		return "", err
	}
	if oldCount != newCount {
		// Defense in depth: --empty=keep above keeps the commit count stable, so
		// this should not trigger. If some git build drops empty commits anyway,
		// the positional remap can no longer be trusted — unwind to the old tip
		// and defer to a per-review rebase rather than write wrong tips.
		_ = gitexec.RunNoHooks(ctx, workdir, "reset", "--hard", branchTip)
		return "", repostate.RecoveryErr(
			fmt.Sprintf("%d of the stack's commit(s) were dropped as empty %s", oldCount-newCount, droppedOn),
			"gs review rebase --stack --onto <base>",
		)
	}

	if m != nil {
		if err := RemapManifestTips(ctx, workdir, m, newTip, commitsAbove); err != nil {
			return "", fmt.Errorf("remap tips: %w", err)
		}
		if err := manifest.Save(workdir, m); err != nil {
			return "", err
		}
	}
	if err := manifest.AddPendingForce(workdir, branchName); err != nil {
		return "", err
	}
	return newTip, nil
}
