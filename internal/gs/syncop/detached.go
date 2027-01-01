package syncop

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// detachedPosition is where a detached HEAD sat on the stack (after
// gs checkout R<n>) before sync checked the branch out to bring it current.
// It names the slice, not the commit, so restore finds the same place on the
// rebased stack.
type detachedPosition struct {
	branch string
	head   string
	// reviewID is the review whose slice holds HEAD; "" means a commit
	// above the top review, which no review covers yet.
	reviewID string
	// below counts the commits between HEAD and the slice's tip.
	below int
}

// label names the position the way gs checkout takes it.
func (p *detachedPosition) label() string {
	if p.reviewID == "" {
		return shortSHA(p.head) + " (above the top review)"
	}
	if p.below > 0 {
		return p.reviewID + "~" + strconv.Itoa(p.below)
	}
	return p.reviewID
}

// stackSlices returns the stack's slice tips bottom-up: each review's tip,
// then the branch tip when commits sit above the top review (with id "").
func stackSlices(ctx context.Context, workdir, branch string, m *manifest.Manifest) (ids, tips []string) {
	for _, r := range m.Reviews {
		ids = append(ids, r.ReviewID)
		tips = append(tips, r.TipSHA)
	}
	if tip, err := trunk.RevParse(ctx, workdir, "refs/heads/"+branch); err == nil && len(tips) > 0 && tip != tips[len(tips)-1] {
		ids = append(ids, "")
		tips = append(tips, tip)
	}
	return ids, tips
}

// sliceOf returns the index of the slice that holds sha: the lowest slice
// whose tip has sha in its history. sha must be a commit of the branch and
// not one of its base's (forkRefs): those belong to no review. -1 when sha
// is not on the stack.
func sliceOf(ctx context.Context, workdir, branch, sha string, tips, forkRefs []string) int {
	if !isAncestor(ctx, workdir, sha, "refs/heads/"+branch) {
		return -1
	}
	for _, ref := range forkRefs {
		if isAncestor(ctx, workdir, sha, ref) {
			return -1
		}
	}
	for i, tip := range tips {
		if isAncestor(ctx, workdir, sha, tip) {
			return i
		}
	}
	return -1
}

// attachDetachedStack lets gs sync run from a detached HEAD on the stack.
// Every sync step rebases or resets the checked-out branch, so with HEAD
// detached they all used to skip and sync said "already in sync" while the
// base had moved. When HEAD is detached at a commit of the recorded stack
// branch, this checks the branch out and returns where HEAD was, for
// restore to put it back once the branch is current. A detached HEAD off the
// stack is refused (there is no position to return to); attached HEADs,
// manifest-only syncs and clones with no recorded stack return nil and sync
// runs as before. A detached HEAD whose recorded branch is the default
// branch is refused too: sync moves trunk only when it is checked out. A
// manifest-only sync skips that check, because gs submit runs one after
// every land and a land from a detached HEAD must not end in an error.
func attachDetachedStack(ctx context.Context, workdir string, opts Opts) (*detachedPosition, error) {
	if _, err := headBranch(ctx, workdir); err == nil {
		return nil, nil
	}
	if opts.ManifestOnly {
		return nil, nil
	}
	head, err := trunk.RevParse(ctx, workdir, "HEAD")
	if err != nil {
		return nil, nil
	}
	branch, _ := manifest.LoadLastBranch(workdir)
	if branch == "" {
		return nil, nil
	}
	if branch == trunk.DefaultBranch(ctx, workdir, "origin") {
		return nil, repostate.CodedRecoveryErr("detached_head",
			fmt.Sprintf("HEAD is detached at %s; gs sync updates %s only when it is checked out", shortSHA(head), branch),
			"gs top   (then gs sync)")
	}
	m, err := manifest.LoadForBranch(workdir, branch)
	if err != nil || m == nil || len(m.Reviews) == 0 {
		return nil, nil
	}
	ids, tips := stackSlices(ctx, workdir, branch, m)
	forkRefs := stackbase.ForkRefs(ctx, workdir, "origin", branch, stackbase.ForManifest(ctx, workdir, "origin", branch, m))
	i := sliceOf(ctx, workdir, branch, head, tips, forkRefs)
	if i < 0 {
		return nil, repostate.CodedRecoveryErr("detached_head",
			fmt.Sprintf("HEAD is detached at %s, which is not a commit of %s's stack", shortSHA(head), branch),
			"gs top   (then gs sync)")
	}
	below, err := countCommits(ctx, workdir, head, tips[i])
	if err != nil {
		return nil, err
	}
	if dirty, derr := isDirty(ctx, workdir); derr != nil || dirty {
		return nil, repostate.RecoveryErr("you have uncommitted changes", "commit or stash, then gs sync")
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "checkout", "-q", branch).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("check out %s to sync it: %w\n%s", branch, err, strings.TrimSpace(string(out)))
	}
	return &detachedPosition{branch: branch, head: head, reviewID: ids[i], below: below}, nil
}

// restore puts HEAD back at p on the synced stack: the same review, the same
// number of commits below its tip. It returns the line sync prints, "" when
// HEAD ends where it started. A paused rebase is left alone (it finishes on
// the branch), and a review that left the stack (it landed) leaves HEAD on
// the branch, as gs top would.
func (p *detachedPosition) restore(ctx context.Context, workdir string) string {
	if st, _ := gsstate.Read(workdir); st != nil && st.Kind == gsstate.KindRebaseInProgress {
		return fmt.Sprintf("note: sync checked out %s to rebase it; you were at %s\n", p.branch, p.label())
	}
	if b, err := headBranch(ctx, workdir); err != nil || b != p.branch {
		return ""
	}
	m, err := manifest.LoadForBranch(workdir, p.branch)
	idx := -1
	var tips []string
	if err == nil && m != nil {
		var ids []string
		ids, tips = stackSlices(ctx, workdir, p.branch, m)
		for i, id := range ids {
			if id == p.reviewID {
				idx = i
			}
		}
	}
	if idx < 0 {
		_ = manifest.ClearLastBranch(workdir)
		return fmt.Sprintf("%s is no longer on the stack; staying on %s\n", p.label(), p.branch)
	}
	target := tips[idx]
	if p.below > 0 {
		// The same offset, when the slice still has that many commits.
		forkRefs := stackbase.ForkRefs(ctx, workdir, "origin", p.branch, stackbase.ForManifest(ctx, workdir, "origin", p.branch, m))
		if sha, err := trunk.RevParse(ctx, workdir, fmt.Sprintf("%s~%d", target, p.below)); err == nil &&
			sliceOf(ctx, workdir, p.branch, sha, tips, forkRefs) == idx {
			target = sha
		}
	}
	id, err := gitexec.CommitID(ctx, workdir, target)
	why := ""
	if err != nil {
		why = err.Error()
	} else if out, cerr := exec.CommandContext(ctx, "git", "-C", workdir, "checkout", "-q", "--detach", id).CombinedOutput(); cerr != nil {
		err, why = cerr, strings.TrimSpace(string(out))
	}
	if err != nil {
		_ = manifest.ClearLastBranch(workdir)
		return fmt.Sprintf("staying on %s; could not return to %s: %s\n", p.branch, p.label(), why)
	}
	if target == p.head {
		return ""
	}
	return fmt.Sprintf("back at %s, now %s (detached; gs top returns to %s)\n", p.label(), shortSHA(target), p.branch)
}

// countCommits is `git rev-list --count from..to`.
func countCommits(ctx context.Context, workdir, from, to string) (int, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-list", "--count", from+".."+to).Output()
	if err != nil {
		return 0, fmt.Errorf("count commits %s..%s: %w", shortSHA(from), shortSHA(to), err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}
