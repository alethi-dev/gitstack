// Package trunk holds the shared logic for reconciling a local base ("trunk")
// branch with its remote counterpart after reviews land: default-branch
// discovery, the single-ref fetch, and the divergence/safety decision that
// determines whether the local base can fast-forward, can be safely reset
// (its unique commits already landed upstream, e.g. via a squash-land), or
// must be left alone. Both `gs cleanup` and `gs sync` build on these so the
// two commands cannot drift apart in what they consider a safe base move.
package trunk

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
)

// DefaultBranch resolves the remote's default branch from the local
// refs/remotes/<remote>/HEAD symref, falling back to main/master existence
// checks and finally "main".
func DefaultBranch(ctx context.Context, wd, remote string) string {
	return lane.DefaultBranch(ctx, wd, remote)
}

// Fetch updates refs/remotes/<remote>/<base> from the remote.
func Fetch(ctx context.Context, wd, remote, base string) error {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "fetch", remote, "+refs/heads/"+base+":refs/remotes/"+remote+"/"+base).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FetchStack fetches the server tip of branch's stack (an owner branch or
// a contributor's lane, lane.For) into its remote-tracking ref.
//
// A lane the server retired (its whole stack landed, or it was dropped)
// has no tip to fetch: its tracking ref goes too, so the clone stops
// showing it.
func FetchStack(ctx context.Context, wd, remote, branch string) error {
	t := lane.For(ctx, wd, branch)
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "fetch", remote, t.FetchRefspec(remote)).CombinedOutput()
	if err != nil {
		if t.IsLane() && strings.Contains(string(out), "couldn't find remote ref") {
			_ = exec.CommandContext(ctx, "git", "-C", wd, "update-ref", "-d", t.Tracking(remote)).Run()
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// StackTracking is the remote-tracking ref of branch's stack tip.
func StackTracking(ctx context.Context, wd, remote, branch string) string {
	return lane.For(ctx, wd, branch).Tracking(remote)
}

// Diverged reports whether localRef can NOT fast-forward to remoteRef, i.e.
// localRef is not an ancestor of (or equal to) remoteRef.
func Diverged(ctx context.Context, wd, localRef, remoteRef string) bool {
	return !isAncestor(ctx, wd, localRef, remoteRef)
}

// isAncestor reports whether ancestor is an ancestor of (or equal to)
// descendant — i.e. whether descendant can fast-forward from ancestor.
func isAncestor(ctx context.Context, wd, ancestor, descendant string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd, "merge-base", "--is-ancestor", "--end-of-options", ancestor, descendant).Run() == nil
}

// ChangesLanded reports whether the remote (baseRef) already contains every
// change the local base branch introduces. It first performs an in-memory
// 3-way merge of baseRef and base: if merging base's changes into baseRef
// yields baseRef's own tree, base adds nothing new, so its unique commits are
// already landed and resetting base to baseRef loses no work. This is
// squash-aware (it compares content, not commit identity) and read-only.
//
// The merge-tree check goes stale once baseRef moves past the land with
// commits that rework the same regions: replaying base's diff then conflicts,
// even though every one of base's commits landed. So on a merge failure (or
// tree mismatch) it falls back to patch identity for linear unique history: if
// `git cherry` finds an upstream patch-equivalent for every commit unique to
// base, the content landed. Patch identity cannot validate merge-resolution
// deltas, so a merge commit in the unique range refuses the fallback. The
// fallback also can't vouch for multi-commit reviews squashed into one land
// commit (the combined patch matches no single commit), so those still report
// "not landed" once baseRef has moved on — callers refuse rather than risk a
// destructive reset, same as on any git error.
func ChangesLanded(ctx context.Context, wd, base, baseRef string) bool {
	return revChangesLanded(ctx, wd, "refs/heads/"+base, baseRef)
}

// revChangesLanded is ChangesLanded for any revision, not just a local
// branch.
func revChangesLanded(ctx context.Context, wd, branchRef, baseRef string) bool {
	merged, err := mergeTree(ctx, wd, baseRef, branchRef)
	if err == nil {
		baseRefTree, terr := RevParse(ctx, wd, baseRef+"^{tree}")
		if terr == nil && merged == baseRefTree {
			return true
		}
	}
	hasMerge, err := uniqueHistoryHasMerge(ctx, wd, branchRef, baseRef)
	if err != nil || hasMerge {
		return false
	}
	return cherryLanded(ctx, wd, branchRef, baseRef)
}

// ForkPoint returns where the stack on branch starts relative to baseRef:
// the merge-base of branch and baseRef, or the merge-base with one of
// forkRefs when that is closer (a descendant). forkRefs name the other remote
// branches a stack may still sit on: a stack retargeted from main to a
// release branch keeps main's newer commits below its own until it is
// rebased, and those commits are not the stack's.
func ForkPoint(ctx context.Context, wd, branch, baseRef string, forkRefs ...string) (string, error) {
	fork, err := gitLine(ctx, wd, "merge-base", "--end-of-options", branch, baseRef)
	if err != nil {
		return "", fmt.Errorf("merge-base %s %s: %w", branch, baseRef, err)
	}
	for _, ref := range forkRefs {
		f, err := gitLine(ctx, wd, "merge-base", "--end-of-options", branch, ref)
		if err != nil || f == fork {
			continue
		}
		if isAncestor(ctx, wd, fork, f) {
			fork = f
		}
	}
	return fork, nil
}

// StackChangesLanded is ChangesLanded for a stack branch that may sit on one
// of forkRefs rather than on baseRef (see ForkPoint). Commits below the
// closest fork point are on a remote branch already, so they are never work
// at risk; only the changes above it must be on baseRef. When no forkRef is
// closer than baseRef's own merge-base, this is exactly ChangesLanded.
//
// The merge-tree check merges baseRef and branch with the fork point as the
// merge base, and the patch-identity fallback lists only the commits above
// it (`git cherry <baseRef> <branch> <fork>`).
func StackChangesLanded(ctx context.Context, wd, branch, baseRef string, forkRefs ...string) bool {
	return CommitChangesLanded(ctx, wd, "refs/heads/"+branch, baseRef, forkRefs...)
}

// CommitChangesLanded is StackChangesLanded for the history ending at rev (a
// commit or full ref name) instead of a local branch: whether every change
// rev introduces above its fork point is already on baseRef.
func CommitChangesLanded(ctx context.Context, wd, rev, baseRef string, forkRefs ...string) bool {
	branchRef := rev
	mergeBase, err := gitLine(ctx, wd, "merge-base", "--end-of-options", branchRef, baseRef)
	if err != nil {
		return revChangesLanded(ctx, wd, branchRef, baseRef)
	}
	fork, err := ForkPoint(ctx, wd, branchRef, baseRef, forkRefs...)
	if err != nil || fork == mergeBase {
		return revChangesLanded(ctx, wd, branchRef, baseRef)
	}
	merged, err := mergeTreeFrom(ctx, wd, fork, baseRef, branchRef)
	if err == nil {
		baseRefTree, terr := RevParse(ctx, wd, baseRef+"^{tree}")
		if terr == nil && merged == baseRefTree {
			return true
		}
	}
	hasMerge, err := uniqueHistoryHasMerge(ctx, wd, branchRef, fork)
	if err != nil || hasMerge {
		return false
	}
	return cherryLanded(ctx, wd, branchRef, baseRef, fork)
}

// uniqueHistoryHasMerge reports whether branch has a merge commit that is not
// reachable from baseRef. Any command error is returned to the caller so it
// can conservatively refuse the patch-identity fallback.
func uniqueHistoryHasMerge(ctx context.Context, wd, branch, baseRef string) (bool, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-list", "--min-parents=2", "--max-count=1", "--end-of-options", baseRef+".."+branch).Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// cherryLanded reports whether every commit on branch that is missing from
// baseRef has a patch-equivalent commit on baseRef, per `git cherry`: a `-`
// line is an already-upstream patch, a `+` line is unlanded work. No output
// means no unique commits at all. limit, when set, leaves out the commits it
// reaches. Any git error reports "not landed".
func cherryLanded(ctx context.Context, wd, branch, baseRef string, limit ...string) bool {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd, "cherry", "--end-of-options", baseRef, branch}, limit...)...).Output()
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "+") {
			return false
		}
	}
	return true
}

// mergeTree runs `git merge-tree --write-tree` (git's no-worktree 3-way merge)
// and returns the OID of the resulting tree. git auto-selects the merge base of
// a and b. A non-zero exit (merge conflict, or git too old to support
// --write-tree) returns an error.
func mergeTree(ctx context.Context, wd, a, b string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "merge-tree", "--write-tree", "--end-of-options", a, b).Output()
	if err != nil {
		return "", err
	}
	tree := strings.TrimSpace(string(out))
	if i := strings.IndexByte(tree, '\n'); i >= 0 {
		tree = tree[:i]
	}
	return tree, nil
}

// mergeTreeFrom is mergeTree with base as the merge base instead of the one
// git would pick. `git merge-tree --merge-base` needs git 2.40, and macOS
// ships 2.39, so it merges stand-ins instead: a parentless commit holding
// base's tree, and one commit on top of it for each of a's and b's trees.
// Their only common ancestor is the stand-in for base. The stand-ins are
// unreferenced objects (merge-tree writes its result tree the same way) with
// fixed identities and dates, so a repeated check reuses them.
func mergeTreeFrom(ctx context.Context, wd, base, a, b string) (string, error) {
	root, err := standIn(ctx, wd, base)
	if err != nil {
		return "", err
	}
	sideA, err := standIn(ctx, wd, a, root)
	if err != nil {
		return "", err
	}
	sideB, err := standIn(ctx, wd, b, root)
	if err != nil {
		return "", err
	}
	return mergeTree(ctx, wd, sideA, sideB)
}

// standIn writes a commit holding rev's tree, with parent when given.
func standIn(ctx context.Context, wd, rev string, parent ...string) (string, error) {
	args := []string{"-C", wd, "commit-tree", "--no-gpg-sign", "-m", "gs merge base stand-in", rev + "^{tree}"}
	for _, p := range parent {
		args = append(args, "-p", p)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=gs", "GIT_AUTHOR_EMAIL=gs@localhost", "GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=gs", "GIT_COMMITTER_EMAIL=gs@localhost", "GIT_COMMITTER_DATE=1700000000 +0000",
	)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("commit-tree %s: %w", rev, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitLine(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// RefExists reports whether the ref resolves to a commit locally.
func RefExists(ctx context.Context, wd, ref string) bool {
	return exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() == nil
}

// RevParse resolves a rev to its full OID.
func RevParse(ctx context.Context, wd, rev string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--end-of-options", rev).Output()
	if err != nil {
		return "", fmt.Errorf("rev-parse %s: %w", rev, err)
	}
	return strings.TrimSpace(string(out)), nil
}
