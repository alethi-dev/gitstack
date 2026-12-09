package syncop

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// landedRows is a stack whose bottom reviews landed on the server while this
// clone was not looking (a web land, automerge, a gs submit from another
// clone), with open or never-pushed reviews above them. The local manifest
// still lists the landed reviews and the branch still carries their
// commits, so every push is refused ("review R1 is landed").
type landedRows struct {
	k   int    // rows 0..k-1 landed
	tip string // row k-1's tip: the landed rows' commits end here
}

// detectLandedRows recognizes landedRows in m. ok is false unless the
// landed rows are exactly a bottom prefix of m with at least one row above
// it that the server does not list as landed or abandoned, every review the
// server still keeps in its manifest is one of those rows (a row the clone
// never saw means another clone pushed: the ordinary reconcile handles it),
// and the last landed row's tip is on the branch.
func detectLandedRows(ctx context.Context, workdir, branch string, m *manifest.Manifest, bm *reviewclient.BranchManifest, list []reviewclient.ReviewSummary) (landedRows, bool) {
	var none landedRows
	if m == nil || len(m.Reviews) < 2 {
		return none, false
	}
	status := make(map[string]string, len(list))
	for _, r := range list {
		status[r.ReviewID] = r.Status
	}
	k := 0
	for k < len(m.Reviews) && status[m.Reviews[k].ReviewID] == "landed" {
		k++
	}
	if k == 0 || k == len(m.Reviews) {
		return none, false
	}
	upper := make([]string, 0, len(m.Reviews)-k)
	for _, r := range m.Reviews[k:] {
		if s := status[r.ReviewID]; s == "landed" || s == "abandoned" {
			return none, false
		}
		upper = append(upper, r.ReviewID)
	}
	if bm != nil && bm.Manifest != nil {
		for _, r := range bm.Manifest.Reviews {
			if !slices.Contains(upper, r.ReviewID) {
				return none, false
			}
		}
	}
	tip := m.Reviews[k-1].TipSHA
	branchTip, err := trunk.RevParse(ctx, workdir, "refs/heads/"+branch)
	if err != nil || branchTip != m.BranchTip || !isAncestor(ctx, workdir, tip, branchTip) {
		return none, false
	}
	return landedRows{k: k, tip: tip}, true
}

// serverRestackCovers reports whether the server already restacked the
// reviews of m above its k landed rows and this clone has nothing it
// lacks: the server's manifest lists exactly those reviews, in order, each
// local tip is a version of its review the server recorded, and no commit
// sits above the top review. A land restacks the reviews above it on the
// server, so then the ordinary reconcile adopts that restack as it is, as
// gs submit's own update does, instead of replaying the reviews here and
// pushing patchsets that only repeat it.
func serverRestackCovers(m *manifest.Manifest, k int, bm *reviewclient.BranchManifest, list []reviewclient.ReviewSummary) bool {
	if bm == nil || bm.Manifest == nil || k >= len(m.Reviews) {
		return false
	}
	upper := m.Reviews[k:]
	if len(bm.Manifest.Reviews) != len(upper) || m.BranchTip != upper[len(upper)-1].TipSHA {
		return false
	}
	tips := map[string][]string{}
	for _, r := range list {
		for _, ps := range r.Patchsets {
			tips[r.ReviewID] = append(tips[r.ReviewID], ps.TipSHA)
		}
	}
	for i, r := range upper {
		if bm.Manifest.Reviews[i].ReviewID != r.ReviewID || r.TipSHA == "" || !slices.Contains(tips[r.ReviewID], r.TipSHA) {
			return false
		}
	}
	return true
}

// landedCommitsSafe reports whether dropping the commits that end at tip
// loses nothing: each is a version of one of the branch's reviews the
// server keeps (the clone never touched the landed reviews), or together
// they change nothing baseRef lacks (the copy an older gs rebased onto the
// base, which left them as empty commits).
func landedCommitsSafe(ctx context.Context, workdir, tip, baseRef string, forkRefs []string, list []reviewclient.ReviewSummary) bool {
	args := append([]string{"-C", workdir, "rev-list", tip, "--not", baseRef}, forkRefs...)
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return false
	}
	known := recordedCommits(list)
	recorded := true
	for _, sha := range strings.Fields(string(out)) {
		if _, ok := known[sha]; !ok {
			recorded = false
			break
		}
	}
	return recorded || trunk.CommitChangesLanded(ctx, workdir, tip, baseRef, forkRefs...)
}

// landedRowsStep drops reviews that landed behind this clone's back from the
// bottom of the stack: it takes their rows out of the manifest and their
// commits off the branch, rebases the reviews above onto the stack's base,
// and pushes. Without it sync kept the landed rows (a manifest the server
// never saw reads as local work), and every push was refused because it
// still listed a landed review, so gs sync and gs push pointed at each
// other forever. handled is false when the stack is not in that shape, or
// when the server's restack already covers it (serverRestackCovers): then
// msg names the landed reviews and the reconcile adopts the restack.
func landedRowsStep(ctx context.Context, workdir string, opts Opts, fetch func(context.Context) (*reviewclient.BranchManifest, error), reviews branchReviewsFunc, pushFn restackPushFn) (string, bool, error) {
	if opts.ManifestOnly || opts.DiscardLocalEdits || reviews == nil {
		return "", false, nil
	}
	branch, err := headBranch(ctx, workdir)
	if err != nil {
		return "", false, nil
	}
	m, err := manifest.LoadForBranch(workdir, branch)
	if err != nil || m == nil || len(m.Reviews) < 2 {
		return "", false, nil
	}
	list, err := reviews(ctx)
	if err != nil {
		return "", false, nil
	}
	bm, err := fetch(ctx)
	if err != nil {
		return "", false, nil
	}
	lr, ok := detectLandedRows(ctx, workdir, branch, m, bm, list)
	if !ok {
		return "", false, nil
	}
	landed := make([]string, 0, lr.k)
	for _, r := range m.Reviews[:lr.k] {
		landed = append(landed, r.ReviewID)
	}
	base := stackbase.ForManifest(ctx, workdir, "origin", branch, m)
	dropped := fmt.Sprintf("dropped %s from the stack (landed on %s)\n", strings.Join(landed, ", "), base)
	// The ordinary reconcile adopts the server's restack; msg is only the
	// note it follows.
	if serverRestackCovers(m, lr.k, bm, list) {
		return dropped, false, nil
	}
	if dirty, derr := isDirty(ctx, workdir); derr != nil || dirty {
		return "", true, repostate.RecoveryErr("you have uncommitted changes", "commit or stash, then gs sync")
	}

	if err := trunk.Fetch(ctx, workdir, "origin", base); err != nil {
		return "", true, fmt.Errorf("fetch origin/%s: %w", base, err)
	}
	baseRef := "refs/remotes/origin/" + base
	newBase, err := trunk.RevParse(ctx, workdir, baseRef)
	if err != nil {
		return "", true, err
	}
	forkRefs := stackbase.ForkRefs(ctx, workdir, "origin", branch, base)
	if !landedCommitsSafe(ctx, workdir, lr.tip, baseRef, forkRefs, list) {
		return "", true, repostate.RecoveryErr(
			fmt.Sprintf("%s landed on the server, but this branch's copy of it has changes %s does not have; sync will not drop them",
				strings.Join(landed, ", "), base),
			fmt.Sprintf("gs checkout %s and gs amend it to match what landed (carry the extra changes in a review above it), then gs sync", landed[len(landed)-1]))
	}

	snapshot, err := manifest.MarshalBlob(m)
	if err != nil {
		return "", true, err
	}
	pruned := *m
	pruned.Reviews = slices.Clone(m.Reviews[lr.k:])
	if err := manifest.Save(workdir, &pruned); err != nil {
		return "", true, err
	}
	// lr.tip as a fork ref makes the replay start above the landed commits,
	// so they leave the branch instead of riding along as empty commits.
	res, err := commitop.RestackOnto(ctx, workdir, newBase, append(forkRefs, lr.tip)...)
	if err != nil {
		if errors.Is(err, commitop.ErrRebaseConflict) {
			// gs sync --abort puts the landed rows back with the branch.
			if st, _ := gsstate.Read(workdir); st != nil {
				st.Manifest = &gsstate.ManifestSnapshot{Body: snapshot}
				_ = gsstate.Write(workdir, st)
			}
			return "", true, repostate.RecoveryErr(
				"rebasing the stack onto "+base+" after dropping landed "+strings.Join(landed, ", ")+" hit a conflict",
				"resolve, gs add <files>, then gs sync --continue   (or 'gs sync --abort' to discard)")
		}
		_ = manifest.Save(workdir, m)
		return "", true, err
	}
	// The server's branch still ends at the landed commits, so the push
	// replaces it. Arm the lease from a fresh remote-tracking ref (see
	// healAheadOfServer); restacks that rebased already armed it.
	if err := manifest.AddPendingForce(workdir, branch); err != nil {
		return "", true, fmt.Errorf("record pending force for %s: %w", branch, err)
	}
	_ = trunk.FetchStack(ctx, workdir, "origin", branch)

	pres, err := pushFn(ctx, workdir)
	if err != nil {
		return "", true, repostate.RecoveryErr(
			fmt.Sprintf("dropped landed %s and rebased the stack onto %s locally, but pushing failed: %v", strings.Join(landed, ", "), base, err),
			"gs push")
	}
	msg := dropped
	if len(res.Rebased) > 0 {
		msg += fmt.Sprintf("rebased %s onto %s\n", strings.Join(res.Rebased, " "), base)
	}
	if pres != nil {
		msg += pres.ResolveOutcomeLines()
	}
	return msg, true, nil
}
