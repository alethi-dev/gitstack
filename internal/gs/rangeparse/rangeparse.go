// Package rangeparse resolves the positional range argument for
// `gs review create` and the single-endpoint argument for
// `gs review split --at`. It shells out to git using the same pattern as
// internal/gs/commitop and loads the manifest via internal/manifest.
//
// Resolution rules for Resolve:
//
//  1. --last N set: range = <top-uncovered-base>..HEAD, but only when the
//     uncovered region has exactly N commits. Otherwise returns
//     ErrLastMismatch — using HEAD~N blindly would leave a gap between the
//     previous review's tip and the new review's base, violating manifest
//     contiguity. expr must be empty.
//  2. expr empty: range = <top-uncovered-base>..HEAD. Base is the tip of
//     the topmost review in the manifest, or the merge-base with the
//     default branch when no reviews exist.
//  3. expr contains "..": split into left/right, resolve each endpoint.
//     A..B keeps git revspec semantics: after A, through B inclusive. Use
//     `c1..HEAD` to carve everything above c1 through the branch tip.
//  4. Otherwise: treat expr as a single endpoint naming JUST that one
//     commit. `create c5` carves the review (parent(c5), c5] — only c5.
//     (Breaking change 2026-06: a bare endpoint used to mean endpoint
//     through HEAD; that now requires the explicit `c5..HEAD` form.)
//     Contiguity is still enforced downstream: if parent(c5) doesn't equal
//     the previous review's tip, runCreate rejects with the overlap hint.
//
// Endpoint resolution:
//
//	a. c<n> (lowercase only): index into the full set of commits on this
//	   branch above the base (merge-base with the stack's base branch),
//	   oldest-first. c1 = oldest commit on the branch. Matches the
//	   numbering shown by `gs stack --commits` so users can copy what
//	   they see. Out-of-range → ErrCommitNumOutOfRange.
//	b. Anything else: handed to `git rev-parse --verify <expr>^{commit}`.
package rangeparse

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Sentinel errors. Return these directly (never wrapped) so callers can
// use errors.Is.
var (
	ErrConflictingArgs      = errors.New("--last and a range expression are mutually exclusive")
	ErrCommitNumOutOfRange  = errors.New("commit number out of range")
	ErrNoUncoveredCommits   = errors.New("no commits to review - uncovered region is empty")
	ErrUncoveredBaseUnknown = errors.New("no reviews and no default branch - pass an explicit range")
	ErrLastMismatch         = errors.New("--last N must match the uncovered commit count")
)

var commitNumRe = regexp.MustCompile(`^c([0-9]+)$`)

// Resolve interprets the positional range argument for `gs review create`.
// expr is what the user typed (possibly empty). last is the value of --last
// (0 if unset). Returns a canonical "<base-sha>..<tip-sha>" string suitable
// for review.Options.Range. When resolving fails because the repo's default
// branch is still empty, the error says so and points at `gs repo seed`
// (see stackbase.CheckSeeded) in place of the git failure.
func Resolve(ctx context.Context, wd string, expr string, last int) (string, error) {
	r, err := resolve(ctx, wd, expr, last)
	if err != nil {
		if serr := stackbase.CheckSeeded(ctx, wd, "origin"); serr != nil {
			return "", serr
		}
	}
	return r, err
}

func resolve(ctx context.Context, wd string, expr string, last int) (string, error) {
	// Rule 1: --last N — sanity-check that exactly N uncovered commits exist,
	// then resolve to the default uncovered range. Blindly using HEAD~N would
	// produce a base that floats inside the uncovered region, leaving a gap
	// between the previous review's tip and the new review's base.
	if last > 0 {
		if expr != "" {
			return "", ErrConflictingArgs
		}
		head, err := gitOut(ctx, wd, "rev-parse", "HEAD")
		if err != nil {
			return "", fmt.Errorf("git rev-parse HEAD: %w", err)
		}
		base, err := uncoveredBase(ctx, wd)
		if err != nil {
			return "", err
		}
		count, err := revListCount(ctx, wd, base+".."+head)
		if err != nil {
			return "", err
		}
		if count == 0 {
			return "", ErrNoUncoveredCommits
		}
		if count != last {
			return "", fmt.Errorf("%w: have %d uncovered, --last %d", ErrLastMismatch, count, last)
		}
		return base + ".." + head, nil
	}

	// Rule 2: empty expr — default range.
	if expr == "" {
		return resolveDefaultRange(ctx, wd)
	}

	// Rule 3: explicit ".." range.
	if idx := strings.Index(expr, ".."); idx >= 0 {
		leftExpr := expr[:idx]
		rightExpr := expr[idx+2:]
		left, err := resolveEndpoint(ctx, wd, leftExpr)
		if err != nil {
			return "", err
		}
		right, err := resolveEndpoint(ctx, wd, rightExpr)
		if err != nil {
			return "", err
		}
		return left + ".." + right, nil
	}

	// Rule 4: single endpoint → JUST that one commit. The new review covers
	// (parent(endpoint), endpoint]. "Through HEAD" must be written
	// explicitly as `<endpoint>..HEAD`.
	ep, err := resolveEndpoint(ctx, wd, expr)
	if err != nil {
		return "", err
	}
	base, err := gitOut(ctx, wd, "rev-parse", ep+"^")
	if err != nil {
		return "", fmt.Errorf("git rev-parse %s^: %w", ep, err)
	}
	return base + ".." + ep, nil
}

// ResolveEndpoint resolves a single endpoint (no ".."), for callers like
// `gs review split --at <endpoint>`. Same rules as Resolve's endpoint logic.
func ResolveEndpoint(ctx context.Context, wd string, expr string) (string, error) {
	return resolveEndpoint(ctx, wd, expr)
}

// resolveDefaultRange returns <top-uncovered-base>..HEAD.
func resolveDefaultRange(ctx context.Context, wd string) (string, error) {
	head, err := gitOut(ctx, wd, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}

	base, err := uncoveredBase(ctx, wd)
	if err != nil {
		return "", err
	}

	if base == head {
		return "", ErrNoUncoveredCommits
	}

	// Verify there are actually commits in the range.
	count, err := revListCount(ctx, wd, base+".."+head)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "", ErrNoUncoveredCommits
	}

	return base + ".." + head, nil
}

// uncoveredBase returns the SHA of the topmost review's tip (the base of the
// uncovered region above it), or the merge-base with the default branch if
// no reviews exist.
func uncoveredBase(ctx context.Context, wd string) (string, error) {
	m, err := manifest.Load(wd)
	if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return "", fmt.Errorf("manifest: %w", err)
	}

	// Manifest present and has reviews: the top review's tip is the base.
	if m != nil && len(m.Reviews) > 0 {
		top := m.Reviews[len(m.Reviews)-1].TipSHA
		return top, nil
	}

	// No reviews — use merge-base with the default branch.
	defaultBranch, err := inferDefaultBranch(ctx, wd)
	if err != nil || defaultBranch == "" {
		return "", ErrUncoveredBaseUnknown
	}

	mb, err := gitOut(ctx, wd, "merge-base", "HEAD", defaultBranch)
	if err != nil {
		return "", ErrUncoveredBaseUnknown
	}
	return mb, nil
}

// resolveEndpoint resolves a single endpoint expression to a commit SHA.
func resolveEndpoint(ctx context.Context, wd string, expr string) (string, error) {
	// c<n>: index into uncovered region, bottom-up.
	if m := commitNumRe.FindStringSubmatch(expr); m != nil {
		n, _ := strconv.Atoi(m[1])
		return resolveCommitNum(ctx, wd, n)
	}

	// Fall through to git rev-parse.
	sha, err := gitOut(ctx, wd, "rev-parse", "--verify", expr+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("git rev-parse %q: %w", expr, err)
	}
	return sha, nil
}

// resolveCommitNum resolves c<n> into a commit SHA by walking the branch's
// full commit list (above the merge-base with the default branch), oldest-
// first. c1 = oldest commit on the branch. This matches what
// `gs stack --commits` displays so users can reference the numbers they see.
func resolveCommitNum(ctx context.Context, wd string, n int) (string, error) {
	if n <= 0 {
		return "", ErrCommitNumOutOfRange
	}

	head, err := gitOut(ctx, wd, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}

	base, err := branchBase(ctx, wd)
	if err != nil {
		return "", err
	}

	// List commits oldest-first.
	out, err := gitOutRaw(ctx, wd, "rev-list", "--reverse", base+".."+head)
	if err != nil {
		return "", fmt.Errorf("git rev-list --reverse %s..HEAD: %w", base, err)
	}

	lines := nonEmptyLines(out)
	if len(lines) == 0 || n > len(lines) {
		return "", ErrCommitNumOutOfRange
	}
	return lines[n-1], nil
}

// branchBase returns the merge-base of HEAD with the default branch. Matches
// what internal/stack.CollectCommits uses so c<n> numbering is consistent
// between the resolver and the renderer.
func branchBase(ctx context.Context, wd string) (string, error) {
	defaultBranch, err := inferDefaultBranch(ctx, wd)
	if err != nil || defaultBranch == "" {
		return "", ErrUncoveredBaseUnknown
	}
	mb, err := gitOut(ctx, wd, "merge-base", "HEAD", defaultBranch)
	if err != nil {
		return "", ErrUncoveredBaseUnknown
	}
	return mb, nil
}

// inferDefaultBranch returns the ref the branch's commits are counted from:
// the stack's base branch (the remote's default branch unless the stack
// lands into another one; see internal/gs/stackbase) as its remote-tracking
// ref origin/<base>. Returns "" when that ref does not resolve.
func inferDefaultBranch(ctx context.Context, wd string) (string, error) {
	branch, _ := gitOut(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD")
	if branch == "" {
		branch, _ = manifest.LoadLastBranch(wd)
	}
	candidate := "origin/" + stackbase.Resolve(ctx, wd, "origin", branch)
	if _, err := gitOut(ctx, wd, "rev-parse", "--verify", "--quiet", candidate+"^{commit}"); err != nil {
		return "", nil
	}
	return candidate, nil
}

// revListCount returns the number of commits in from..to.
func revListCount(ctx context.Context, wd string, rangeExpr string) (int, error) {
	out, err := gitOut(ctx, wd, "rev-list", "--count", "--end-of-options", rangeExpr)
	if err != nil {
		return 0, fmt.Errorf("git rev-list --count %s: %w", rangeExpr, err)
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("git rev-list --count returned %q: %w", out, err)
	}
	return n, nil
}

// nonEmptyLines splits a string on newlines and filters empty lines.
func nonEmptyLines(s string) []string {
	parts := strings.Split(s, "\n")
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// gitOut runs git with the given args in wd, returns trimmed stdout.
func gitOut(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitOutRaw returns untrimmed stdout (preserves newlines for line splitting).
func gitOutRaw(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
