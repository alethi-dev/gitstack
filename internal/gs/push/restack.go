package push

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// adoptCleanRestack detects a stack that was rebased out-of-band — a raw
// `git rebase`, which is exactly what the server's own "rebase locally and gs
// push" recovery leads an author to run — and adopts it so the follow-up push
// needs no --force flag. It returns true when it remapped the manifest onto the
// rebased history, saved it, and armed pending-force (so the push force-updates
// with --force-with-lease); false with no side effects when this is not a clean
// restack, leaving the normal non-fast-forward push and its diagnosis intact.
//
// "Clean restack" means all of:
//   - the manifest's recorded branch tip (what the server still has) is no longer
//     an ancestor of HEAD — a history rewrite, not a fast-forward;
//   - every commit that recorded tip carried is patch-equivalent to a commit now
//     on HEAD (git cherry reports no unmatched '+'), so nothing was dropped;
//   - the rebased stack preserved the commit count against the base HEAD now sits
//     on, so the positional remap is trustworthy.
//
// The positional remap (each review's new tip = HEAD~<commits above it>) is
// commitop.CommitsAbove + commitop.RemapManifestTips — the same helper gs
// sync's own restack path arms --force-with-lease off. The pre-rebase tips it
// counts against are still reachable: the rebase orphaned them but they are
// not yet gc'd.
func adoptCleanRestack(ctx context.Context, workdir, branch string, m *manifest.Manifest) (bool, error) {
	head, err := trunk.RevParse(ctx, workdir, "HEAD")
	if err != nil || head == "" {
		return false, nil
	}
	oldTip := m.BranchTip
	if oldTip == "" || oldTip == head {
		return false, nil // manifest already tracks HEAD; nothing rewritten
	}
	// A fast-forward (recorded tip is an ancestor of HEAD) is not a rewrite and
	// pushes fine without force — leave it to the normal path.
	if isAncestor(ctx, workdir, oldTip, head) {
		return false, nil
	}
	// Every recorded commit must be patch-present on HEAD. `git cherry <HEAD>
	// <oldTip>` lists oldTip's commits missing from HEAD's line: a '-' has a
	// patch-equivalent on HEAD, a '+' does not. Any '+' means this is not a clean
	// restack (an amend, a dropped commit, divergent work) — refuse to force.
	oldCount, clean := cherryClean(ctx, workdir, head, oldTip)
	if !clean || oldCount == 0 {
		return false, nil
	}
	// Confirm the rebased stack kept the same commit count against the base HEAD
	// now sits on. Guards against a rebase that dropped or added commits, which
	// would make the positional remap point at the wrong SHA.
	base := stackbase.ForManifest(ctx, workdir, "origin", branch, m)
	newBase, err := trunk.RevParse(ctx, workdir, "refs/remotes/origin/"+base)
	if err != nil || newBase == "" {
		return false, nil
	}
	// The count only means "stack height" when the rebase target is actually an
	// ancestor of HEAD (the intended flow: the author rebased onto fetched
	// origin/<base>, the stack's base). If it isn't, the positional remap can't be trusted — bail.
	if !isAncestor(ctx, workdir, newBase, head) {
		return false, nil
	}
	newCount, err := countRange(ctx, workdir, newBase, head)
	if err != nil || newCount != oldCount {
		return false, nil
	}
	// Remap each review's tip to HEAD~<commits above its old tip> via the shared
	// helper. The helper is all-or-nothing — on error it leaves the manifest
	// unmodified by construction — so a mid-remap failure changes nothing
	// (this function's contract: false means no side effects).
	// Counted against the recorded tip: the checks above guarantee HEAD is
	// that stack rebased, with nothing on top of it.
	commitsAbove, err := commitop.CommitsAbove(ctx, workdir, m, oldTip)
	if err != nil {
		return false, nil
	}
	if err := commitop.RemapManifestTips(ctx, workdir, m, head, commitsAbove); err != nil {
		return false, nil
	}
	if err := manifest.Save(workdir, m); err != nil {
		return false, fmt.Errorf("adopt restack: save manifest: %w", err)
	}
	if err := manifest.AddPendingForce(workdir, branch); err != nil {
		return false, fmt.Errorf("adopt restack: record pending force: %w", err)
	}
	return true, nil
}

func gitLine(ctx context.Context, workdir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", workdir}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func isAncestor(ctx context.Context, workdir, ancestor, descendant string) bool {
	return exec.CommandContext(ctx, "git", "-C", workdir,
		"merge-base", "--is-ancestor", "--end-of-options", ancestor, descendant).Run() == nil
}

// countRange returns the number of commits in from..to (commits reachable from
// to but not from). Returns 0 for empty/equal endpoints.
func countRange(ctx context.Context, workdir, from, to string) (int, error) {
	if from == "" || to == "" || from == to {
		return 0, nil
	}
	out, err := gitLine(ctx, workdir, "rev-list", "--count", "--end-of-options", from+".."+to)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ch := range out {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("rev-list --count returned %q", out)
		}
		n = n*10 + int(ch-'0')
	}
	return n, nil
}

// cherryClean reports whether every commit in head that is absent from upstream
// is patch-equivalent to one on upstream (`git cherry upstream head`: no '+'
// line), and how many such commits there are. A git error reports (0, false).
func cherryClean(ctx context.Context, workdir, upstream, head string) (int, bool) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "cherry", "--end-of-options", upstream, head).Output()
	if err != nil {
		return 0, false
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "+") {
			return 0, false
		}
		count++
	}
	return count, true
}
