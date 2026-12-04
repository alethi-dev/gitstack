package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// A stack's base is the branch its reviews land into. Every open review on a
// branch carries it as Review.BaseBranch; the branch manifest may also name it
// (manifest.Manifest.Base) when it is not the repo's default branch.

// BaseError is a refused stack base, or a branch refused as a stack's home.
// Code says which rule refused it (the Base* constants); Msg is one line,
// safe to show the user.
type BaseError struct {
	Code string
	Msg  string
}

// BaseError codes.
const (
	BaseInvalid = "invalid_base"  // not a valid branch name
	BaseSelf    = "self_base"     // the stack's own branch
	BaseMissing = "missing_base"  // no such branch on the server
	BaseStacked = "stacked_base"  // the base carries open reviews of its own
	BaseOfStack = "base_of_stack" // the stack's branch is another stack's base
	// BaseGitHubManaged: .gitstack/policy.toml marks the base GitHub-managed,
	// so changes reach it through a GitHub PR, never a land here.
	BaseGitHubManaged = "base_github_managed"
)

// ManagedBaseMsg is the refusal for a stack on branch whose base is
// GitHub-managed.
func ManagedBaseMsg(branch, base string) string {
	return fmt.Sprintf("%s is managed on GitHub (.gitstack/policy.toml [mirror] github_managed), so stacks can't land into it here; open a PR from %s into %s on GitHub", base, branch, base)
}

func (e *BaseError) Error() string { return e.Msg }

// StoredStackBase returns the base branch the open reviews on branch already
// target: the bottom review's BaseBranch. Strays (issue #301) are skipped, and
// a carve still waiting for its first push counts. Returns "" when the branch
// has no open review. The records are read through rd, the manifest from
// the git repo at bare.
func StoredStackBase(ctx context.Context, rd Reader, bare, branch string) (string, error) {
	open, err := numberedOpenReviews(ctx, rd, bare, "", branch)
	if err != nil {
		return "", err
	}
	for _, r := range open {
		if r.BaseBranch != "" {
			return r.BaseBranch, nil
		}
	}
	return "", nil
}

// BranchHasOpenReviews reports whether branch carries any open review: a
// stack (or the start of one) lives on it.
func BranchHasOpenReviews(ctx context.Context, rd Reader, branch string) (bool, error) {
	open, err := ListReviews(ctx, rd, Filter{Branch: branch, Status: StatusOpen})
	if err != nil {
		return false, err
	}
	return len(open) > 0, nil
}

// CheckStackBase refuses base as the base of branch's stack unless it is a
// valid branch name, exists on the server, is not branch itself, and carries
// no open stack: landing moves the base's ref, which would move a stack
// branch out from under its own reviews. A refusal is a *BaseError; any other
// error is an infra failure. Callers skip it for the repo's default branch,
// which always qualifies. managed, when not nil, reports whether a branch is
// GitHub-managed (the landing policy, which this package can't read); a
// managed base is refused too. The records are read through rd, the
// branches from the git repo at bare.
func CheckStackBase(ctx context.Context, rd Reader, bare, branch, base string, managed func(branch string) (bool, error)) error {
	if refs.ValidBranchName(base) != nil {
		return &BaseError{Code: BaseInvalid, Msg: fmt.Sprintf("invalid base branch %q", base)}
	}
	if base == branch {
		return &BaseError{Code: BaseSelf, Msg: fmt.Sprintf("a stack cannot land into its own branch %q", base)}
	}
	if _, err := refs.ReadTip(ctx, bare, "refs/heads/"+base); err != nil {
		if errors.Is(err, refs.ErrNoSuchRef) {
			return &BaseError{Code: BaseMissing, Msg: fmt.Sprintf("base branch %q does not exist on the server; push it first", base)}
		}
		return err
	}
	stacked, err := BranchHasOpenReviews(ctx, rd, base)
	if err != nil {
		return err
	}
	if stacked {
		return &BaseError{Code: BaseStacked, Msg: fmt.Sprintf("base branch %q has open reviews of its own; a stack cannot land into another stack's branch", base)}
	}
	if managed != nil {
		ok, err := managed(base)
		if err != nil {
			return err
		}
		if ok {
			return &BaseError{Code: BaseGitHubManaged, Msg: ManagedBaseMsg(branch, base)}
		}
	}
	return nil
}

// CheckStoredBase is the check for a stack whose base is not changing: the
// base passed CheckStackBase when it was set, so only its existence is
// re-checked. Re-running the full check would refuse every push to a stack
// whose base later gained reviews, which the land step refuses anyway.
func CheckStoredBase(ctx context.Context, bare, base string) error {
	if _, err := refs.ReadTip(ctx, bare, "refs/heads/"+base); err != nil {
		if errors.Is(err, refs.ErrNoSuchRef) {
			return &BaseError{Code: BaseMissing, Msg: fmt.Sprintf("base %s no longer exists; retarget with gs review rebase --stack --onto <branch>", base)}
		}
		return err
	}
	return nil
}

// DependentStacks returns the branches whose open reviews land into branch,
// sorted. branch itself is never listed.
func DependentStacks(ctx context.Context, rd Reader, branch string) ([]string, error) {
	open, err := ListReviews(ctx, rd, Filter{Status: StatusOpen})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range open {
		if r.BaseBranch == branch && r.BranchName != branch && !seen[r.BranchName] {
			seen[r.BranchName] = true
			out = append(out, r.BranchName)
		}
	}
	sort.Strings(out)
	return out, nil
}

// CheckStackHome refuses to start a stack on branch while branch is the base
// of another open stack: the new stack's pushes and lands would move the
// branch that stack lands into, the reverse of CheckStackBase's rule.
func CheckStackHome(ctx context.Context, rd Reader, branch string) error {
	deps, err := DependentStacks(ctx, rd, branch)
	if err != nil {
		return err
	}
	if len(deps) > 0 {
		return &BaseError{Code: BaseOfStack, Msg: fmt.Sprintf("%s is the base of the open stack on %s; land or retarget that stack before starting one on %s",
			branch, strings.Join(deps, ", "), branch)}
	}
	return nil
}
