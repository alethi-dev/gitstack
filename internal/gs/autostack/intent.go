package autostack

import (
	"context"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/trunk"
)

// resolveRange returns (base, head) for the current branch: head is HEAD, base
// is the merge-base of HEAD and the stack's base branch (stackBase, or the
// repo's trunk branch when it is "").
func resolveRange(ctx context.Context, wd, remote, stackBase string) (base, head string, err error) {
	if remote == "" {
		remote = "origin"
	}
	head, err = git(ctx, wd, "rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	trunkBranch := stackBase
	if trunkBranch == "" {
		trunkBranch = trunk.DefaultBranch(ctx, wd, remote)
	}
	// Prefer the remote-tracking trunk if present, else the local branch.
	baseRef := "refs/remotes/" + remote + "/" + trunkBranch
	if _, e := git(ctx, wd, "rev-parse", "--verify", "--quiet", baseRef); e != nil {
		baseRef = trunkBranch
	}
	base, err = git(ctx, wd, "merge-base", "HEAD", baseRef)
	if err != nil {
		return "", "", err
	}
	return base, head, nil
}

// deriveIntent builds the engine's intent string from the branch name and the
// subjects of the commits in base..head.
func deriveIntent(ctx context.Context, wd, branch, base, head string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Branch: %s\n\nCommit subjects:\n", branch)
	out, err := git(ctx, wd, "log", "--reverse", "--format=- %s", base+".."+head)
	if err == nil {
		b.WriteString(out)
	}
	return b.String()
}
