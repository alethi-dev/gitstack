package mirrorgit

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// Bounds on the per-branch content check, so a branch forked long ago or one
// touching a huge number of paths costs a few git calls, not a walk that
// grows with the repo. Past a bound the check degrades to the default tip
// alone (the historical scan is skipped), which only ever keeps more.
const (
	// landScanMaxCommits caps the first-parent commits between the branch's
	// fork point and the default tip that the historical scan will walk.
	landScanMaxCommits = 5000
	// landScanMaxPaths caps the paths the branch changes (they are passed to
	// git rev-list as pathspecs).
	landScanMaxPaths = 1000
	// landScanMaxMerges caps the in-memory merges tried per branch.
	landScanMaxMerges = 32
)

// landedByContent reports whether every change branch tip makes has landed on
// the default branch by content, as a squash (or rebase) merge leaves it: the
// commits differ, but some commit on the default branch already holds the
// branch's changes. It returns that commit, or "" when the branch has not
// landed.
//
// "Holds the branch's changes" is `git merge-tree --write-tree <commit> <tip>`
// producing <commit>'s own tree: merging the branch in adds nothing. Merging
// into the default tip is not enough on its own: once the default branch
// reworks the lines a squash-merged branch changed, merging the branch into the
// tip conflicts even though it landed. So the check also walks the default
// branch's first-parent history since the fork point, oldest first, and tries
// each commit that touched a path the branch changes; the squash commit is
// normally the first. The tip is always tried too, within the bounds above.
//
// Deleting a branch this reports as landed loses no content: the returned
// commit is on the default branch and carries every change the branch makes.
// A conflict at a commit means "not landed there", never an error.
func landedByContent(ctx context.Context, bare, tip, defaultTip string) (string, error) {
	base, ok, err := mergeBase(ctx, bare, defaultTip, tip)
	if err != nil || !ok {
		return "", err // unrelated histories never landed
	}
	candidates, err := landCandidates(ctx, bare, base, tip, defaultTip)
	if err != nil {
		return "", err
	}
	for _, c := range candidates {
		ok, err := addsNothing(ctx, bare, c, tip)
		if err != nil {
			return "", err
		}
		if ok {
			return c, nil
		}
	}
	return "", nil
}

// landCandidates lists the default-branch commits worth merging the branch
// into: first-parent commits since base that touched a path the branch
// changes (oldest first, capped), then the default tip.
func landCandidates(ctx context.Context, bare, base, tip, defaultTip string) ([]string, error) {
	var out []string
	paths, err := changedPaths(ctx, bare, base, tip)
	if err != nil {
		return nil, err
	}
	if len(paths) > 0 && len(paths) <= landScanMaxPaths {
		n, err := gitOut(ctx, bare, "rev-list", "--first-parent", "--count", base+".."+defaultTip)
		if err != nil {
			return nil, err
		}
		if count, err := strconv.Atoi(n); err == nil && count <= landScanMaxCommits {
			args := append([]string{"rev-list", "--first-parent", "--reverse", base + ".." + defaultTip, "--"}, paths...)
			// Paths are data: literal pathspecs keep a name like ":(glob)*"
			// from matching anything but itself.
			raw, err := gitStdout(ctx, gitcmd.Options{GitDir: bare, Env: []string{"GIT_LITERAL_PATHSPECS=1"}}, args...)
			if err != nil {
				return nil, err
			}
			out = strings.Fields(raw)
		}
	}
	if len(out) > landScanMaxMerges {
		out = out[:landScanMaxMerges]
	}
	if len(out) == 0 || out[len(out)-1] != defaultTip {
		out = append(out, defaultTip)
	}
	return out, nil
}

// changedPaths lists every path that differs between base and tip, with rename
// detection off so a rename names both sides.
func changedPaths(ctx context.Context, bare, base, tip string) ([]string, error) {
	raw, err := gitStdout(ctx, gitcmd.Options{GitDir: bare}, "diff", "--no-renames", "--name-only", "-z", base, tip)
	if err != nil {
		return nil, err
	}
	var paths []string
	for p := range strings.SplitSeq(raw, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// addsNothing reports whether merging tip into commit leaves commit's tree
// unchanged. A conflicted merge (exit 1) is "no"; any other failure is an
// error.
func addsNothing(ctx context.Context, bare, commit, tip string) (bool, error) {
	raw, err := gitStdout(ctx, gitcmd.Options{GitDir: bare}, "merge-tree", "--write-tree", commit, tip)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	merged, _, _ := strings.Cut(strings.TrimSpace(raw), "\n")
	tree, err := gitOut(ctx, bare, "rev-parse", commit+"^{tree}")
	if err != nil {
		return false, err
	}
	return merged == tree, nil
}

// mergeBase returns the best common ancestor of a and b; ok is false when
// they share no history.
func mergeBase(ctx context.Context, bare, a, b string) (string, bool, error) {
	raw, err := gitStdout(ctx, gitcmd.Options{GitDir: bare}, "merge-base", a, b)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(raw), true, nil
}

// gitStdout runs git and returns its stdout alone (merge-tree prints conflict
// notes after the tree OID, and diff -z output must not pick up stderr). A
// failure wraps the *exec.ExitError, so callers can still read the exit code,
// and carries git's stderr.
func gitStdout(ctx context.Context, opts gitcmd.Options, args ...string) (string, error) {
	out, err := gitcmd.Command(ctx, opts, args...).Output()
	if err != nil {
		var stderr string
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			stderr = strings.TrimSpace(string(exit.Stderr))
		}
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, stderr)
	}
	return string(out), nil
}

// pruneFetchPrefix is the scratch namespace landedViaPullRequests fetches PR
// heads into; it is emptied before and after each use.
const pruneFetchPrefix = "refs/gitstack/prune-pull/"

// landScanMaxPullRequests caps the PR heads one prune fetches.
const landScanMaxPullRequests = 100

// prLand is a stale branch copy's merged PR and where that PR's head landed.
type prLand struct {
	number   int
	landedAt string
}

// landedViaPullRequests handles the branch a mirror left stale: GitHub got the
// PR's last pushes (review fixes) after the bare repo last synced the branch,
// then the PR was squash-merged and its branch deleted on GitHub. The stale tip
// has not landed by content (the later commits reworked its lines), but it is
// an earlier state of a PR head that did.
//
// tips maps each candidate branch to its tip and prs to the merged PRs whose
// head branch had its name. It fetches those PRs' heads (refs/pull/<n>/head,
// which GitHub keeps after the branch is deleted) and reports a branch landed
// when its tip is an ancestor of a PR head and that head landed by content.
// Deleting such a branch drops no change that is not on the default branch:
// its commits are the start of the PR (still on GitHub under refs/pull/<n>/head),
// and the PR's final state is what landed.
func landedViaPullRequests(ctx context.Context, bare, remote, defaultTip string, tips map[string]string, prs map[string][]int) (map[string]prLand, error) {
	seen := map[int]bool{}
	var nums []int
	for b := range tips {
		for _, n := range prs[b] {
			if n > 0 && !seen[n] && len(nums) < landScanMaxPullRequests {
				seen[n] = true
				nums = append(nums, n)
			}
		}
	}
	if len(nums) == 0 {
		return nil, nil
	}
	clearPruneFetch(ctx, bare)
	defer clearPruneFetch(ctx, bare)
	args := []string{"fetch", "--no-tags", "--no-write-fetch-head", remote}
	for _, n := range nums {
		args = append(args, fmt.Sprintf("+refs/pull/%d/head:%s%d", n, pruneFetchPrefix, n))
	}
	// PruneMerged validated remote.
	if _, err := gitNetOut(ctx, bare, args...); err != nil {
		return nil, err
	}
	heads, err := refMap(ctx, bare, pruneFetchPrefix)
	if err != nil {
		return nil, err
	}

	out := map[string]prLand{}
	for b, tip := range tips {
		for _, n := range prs[b] {
			head := heads[strconv.Itoa(n)]
			if head == "" {
				continue
			}
			prefix, err := isAncestor(ctx, bare, tip, head)
			if err != nil {
				return nil, err
			}
			if !prefix {
				continue
			}
			landedAt, err := landedByContent(ctx, bare, head, defaultTip)
			if err != nil {
				return nil, err
			}
			if landedAt != "" {
				out[b] = prLand{number: n, landedAt: landedAt}
				break
			}
		}
	}
	return out, nil
}

// clearPruneFetch deletes the scratch PR-head refs.
func clearPruneFetch(ctx context.Context, bare string) {
	m, err := refMap(ctx, bare, pruneFetchPrefix)
	if err != nil {
		return
	}
	for n := range m {
		_, _ = gitOut(ctx, bare, "update-ref", "-d", pruneFetchPrefix+n)
	}
}
