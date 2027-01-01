// Package checkout implements `gs checkout` (navigate) and `gs top`
// (re-attach). Per design §6 these are pure navigation verbs — they do
// not gate writes. gs commit / gs amend consult HEAD state directly.
package checkout

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/rangeparse"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type CheckoutOpts struct {
	Branch bool
}

type SwitchOpts struct {
	Create bool
	// StartPoint is the commit a created branch starts at, "" for HEAD.
	StartPoint string
}

type CheckoutResult struct {
	SwitchedBranch bool
	Detached       bool
}

// Checkout resolves ref and either switches to a branch or detaches at a stack
// position/commit. ref may be:
//
//   - a review id (R<n>): resolved via the local manifest.
//   - R<n>~k: k commits before R<n>'s tip.
//   - a commit number (c<n>): resolved like the c<n> labels from gs stack --commits.
//   - a local or origin branch name: switches to the branch.
//   - a commit sha or any normal git ref.
//   - a missing-but-valid branch name: creates and switches to that branch —
//     unless the name is stack-shaped (R<n>, r<n>, c<n>), which never falls
//     back to branch creation; pass CheckoutOpts.Branch to force that.
func Checkout(ctx context.Context, workdir, ref string) error {
	_, err := CheckoutWithOptions(ctx, workdir, ref, CheckoutOpts{})
	return err
}

func CheckoutWithOptions(ctx context.Context, workdir, ref string, opts CheckoutOpts) (CheckoutResult, error) {
	if opts.Branch {
		if err := checkoutBranch(ctx, workdir, ref); err != nil {
			return CheckoutResult{}, err
		}
		return CheckoutResult{SwitchedBranch: true}, nil
	}
	if target, ok, err := resolveStackRef(ctx, workdir, ref); err != nil {
		// The ref is stack-shaped (R<n>, r<n>, c<n>) but did not resolve.
		// Falling through to the branch fallbacks here used to silently
		// create a branch literally named "R65" — almost always a mistyped
		// review ref, and the accidental switch strands the current branch's
		// manifest. Refuse; --branch is the explicit escape.
		// Tailor the hint: point at an existing branch when one shadows the
		// name, and offer no branch hint at all for names git would reject
		// (suffixed refs like R2~1).
		switch {
		case branchExists(ctx, workdir, ref):
			return CheckoutResult{}, fmt.Errorf("%w\na branch named %q exists; use 'gs checkout --branch %s' to switch to it", err, ref, ref)
		case validBranchName(ctx, workdir, ref):
			return CheckoutResult{}, fmt.Errorf("%w\nnot falling back to a branch named %q; use 'gs checkout --branch %s' if you really mean a branch with that name", err, ref, ref)
		default:
			return CheckoutResult{}, err
		}
	} else if ok {
		if err := detachAt(ctx, workdir, target); err != nil {
			return CheckoutResult{}, err
		}
		return CheckoutResult{Detached: true}, nil
	}
	if branchExists(ctx, workdir, ref) {
		if err := switchBranch(ctx, workdir, ref, SwitchOpts{}); err != nil {
			return CheckoutResult{}, err
		}
		return CheckoutResult{SwitchedBranch: true}, nil
	}
	target, err := resolveGitRef(ctx, workdir, ref)
	if err == nil {
		if err := detachAt(ctx, workdir, target); err != nil {
			return CheckoutResult{}, err
		}
		return CheckoutResult{Detached: true}, nil
	}
	if validBranchName(ctx, workdir, ref) {
		if err := switchBranch(ctx, workdir, ref, SwitchOpts{Create: true}); err != nil {
			return CheckoutResult{}, err
		}
		return CheckoutResult{SwitchedBranch: true}, nil
	}
	return CheckoutResult{}, fmt.Errorf("branch or ref %q not found", ref)
}

func Switch(ctx context.Context, workdir, branch string, opts SwitchOpts) error {
	return switchBranch(ctx, workdir, branch, opts)
}

func detachAt(ctx context.Context, workdir, target string) error {
	if branch := currentBranch(ctx, workdir); branch != "" {
		if err := manifest.SaveLastBranch(workdir, branch); err != nil {
			return fmt.Errorf("save last-branch: %w", err)
		}
	}
	id, err := gitexec.CommitID(ctx, workdir, target)
	if err != nil {
		return fmt.Errorf("checkout %s: %w", target, err)
	}
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "checkout", "--detach", id)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("checkout %s: %w\n%s", target, err, out)
	}
	return nil
}

func switchBranch(ctx context.Context, workdir, branch string, opts SwitchOpts) error {
	if branch == "" {
		return fmt.Errorf("branch required")
	}
	if !opts.Create {
		if err := maybeCarryMainCommits(ctx, workdir, branch); err != nil {
			return err
		}
	}
	args := []string{"checkout"}
	if opts.Create {
		args = append(args, "-b")
	}
	args = append(args, branch)
	if opts.Create && opts.StartPoint != "" {
		// git would read a start point shaped like an option as one.
		if strings.HasPrefix(opts.StartPoint, "-") {
			return fmt.Errorf("start point %q is not a commit", opts.StartPoint)
		}
		args = append(args, opts.StartPoint)
	}
	if out, err := exec.CommandContext(ctx, "git", append([]string{"-C", workdir}, args...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("checkout %s: %w\n%s", branch, err, out)
	}
	if err := manifest.ClearLastBranch(workdir); err != nil {
		return err
	}
	return nil
}

func checkoutBranch(ctx context.Context, workdir, branch string) error {
	if branchExists(ctx, workdir, branch) {
		return switchBranch(ctx, workdir, branch, SwitchOpts{})
	}
	if !validBranchName(ctx, workdir, branch) {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	return switchBranch(ctx, workdir, branch, SwitchOpts{Create: true})
}

func maybeCarryMainCommits(ctx context.Context, workdir, targetBranch string) error {
	if currentBranch(ctx, workdir) != "main" || targetBranch == "main" {
		return nil
	}
	head, err := revParse(ctx, workdir, "HEAD")
	if err != nil {
		return nil
	}
	originMain, err := revParse(ctx, workdir, "refs/remotes/origin/main")
	if err != nil || originMain == head {
		return nil
	}
	localMainCommits, err := revList(ctx, workdir, originMain+".."+head)
	if err != nil || len(localMainCommits) == 0 {
		return nil
	}
	targetTip, err := branchTip(ctx, workdir, targetBranch)
	if err != nil || targetTip == head {
		return nil
	}
	if !isAncestor(ctx, workdir, targetTip, head) {
		return nil
	}
	targetToHead, err := revList(ctx, workdir, targetTip+".."+head)
	if err != nil || !overlaps(localMainCommits, targetToHead) {
		return nil
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", workdir,
		"update-ref", "refs/heads/"+targetBranch, head).CombinedOutput(); err != nil {
		return fmt.Errorf("move %s to include main commits: %w\n%s", targetBranch, err, out)
	}
	return nil
}

func branchTip(ctx context.Context, workdir, branch string) (string, error) {
	if tip, err := revParse(ctx, workdir, "refs/heads/"+branch); err == nil {
		return tip, nil
	}
	return revParse(ctx, workdir, "refs/remotes/origin/"+branch)
}

func revParse(ctx context.Context, workdir, ref string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--verify", ref+"^{commit}").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func revList(ctx context.Context, workdir, revRange string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-list", "--reverse", revRange).Output()
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

func isAncestor(ctx context.Context, workdir, ancestor, descendant string) bool {
	return exec.CommandContext(ctx, "git", "-C", workdir, "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}

func overlaps(a, b []string) bool {
	seen := make(map[string]struct{}, len(a))
	for _, s := range a {
		seen[s] = struct{}{}
	}
	for _, s := range b {
		if _, ok := seen[s]; ok {
			return true
		}
	}
	return false
}

// ReturnOpts gates `gs top`'s safety check on a dirty worktree.
type ReturnOpts struct {
	Discard bool
}

// Return re-attaches HEAD to the branch recorded in .gitstack/last-branch.
// Refuses on unstaged changes unless opts.Discard is set.
func Return(ctx context.Context, workdir string, opts ReturnOpts) error {
	branch, err := manifest.LoadLastBranch(workdir)
	if err != nil {
		return err
	}
	if branch == "" {
		return fmt.Errorf("no recorded branch - run 'gs checkout R<n>' first")
	}
	if opts.Discard {
		if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "reset", "--hard").CombinedOutput(); err != nil {
			return fmt.Errorf("reset --hard: %w\n%s", err, out)
		}
	} else {
		// Refuse on dirty tracked changes. New untracked files
		// (.gitstack/, etc.) don't count.
		if err := exec.CommandContext(ctx, "git", "-C", workdir, "diff-index", "--quiet", "HEAD", "--").Run(); err != nil {
			return fmt.Errorf("worktree has uncommitted changes; pass --discard to drop them")
		}
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "checkout", branch).CombinedOutput(); err != nil {
		return fmt.Errorf("checkout %s: %w\n%s", branch, err, out)
	}
	if err := manifest.ClearLastBranch(workdir); err != nil {
		return err
	}
	return nil
}

func resolveStackRef(ctx context.Context, workdir, ref string) (string, bool, error) {
	// R<n> or R<n>~k → look up the review's tip in the manifest, then apply
	// the ~k suffix via git rev-parse.
	if isReviewExpr(ref) {
		m, err := manifest.Load(workdir)
		if err != nil {
			// manifest errors self-describe ("manifest: not found"); wrapping
			// with another prefix reads "manifest: manifest: not found".
			return "", true, err
		}
		base, suffix := splitReviewExpr(ref)
		var tip string
		for _, row := range m.Reviews {
			if row.ReviewID == base {
				tip = row.TipSHA
				break
			}
		}
		if tip == "" {
			return "", true, fmt.Errorf("review %s not in local manifest (review ids are global - see 'gs stack')", base)
		}
		if suffix == "" {
			return tip, true, nil
		}
		out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--verify", "--end-of-options", tip+suffix).Output()
		if err != nil {
			return "", true, fmt.Errorf("rev-parse %s%s: %w", tip, suffix, err)
		}
		return strings.TrimSpace(string(out)), true, nil
	}
	if isCommitNumExpr(ref) {
		sha, err := rangeparse.ResolveEndpoint(ctx, workdir, ref)
		if err != nil {
			return "", true, err
		}
		return sha, true, nil
	}
	return "", false, nil
}

func resolveGitRef(ctx context.Context, workdir, ref string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", ref).Output()
	if err != nil {
		return "", fmt.Errorf("rev-parse %s: %w", ref, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func branchExists(ctx context.Context, workdir, branch string) bool {
	if branch == "" {
		return false
	}
	if exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil {
		return true
	}
	return exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch).Run() == nil
}

func validBranchName(ctx context.Context, workdir, branch string) bool {
	if branch == "" {
		return false
	}
	return exec.CommandContext(ctx, "git", "-C", workdir, "check-ref-format", "--branch", branch).Run() == nil
}

// currentBranch is the branch HEAD is on, "" when it is detached.
func currentBranch(ctx context.Context, workdir string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func isReviewExpr(s string) bool {
	if len(s) < 2 || (s[0] != 'R' && s[0] != 'r') {
		return false
	}
	// Allow trailing ~k or ^ syntax.
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			continue
		}
		// First non-digit must start a git rev modifier (~, ^, @)
		return c == '~' || c == '^' || c == '@'
	}
	return true
}

func isCommitNumExpr(s string) bool {
	if len(s) < 2 || s[0] != 'c' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// splitReviewExpr canonicalizes the prefix to capital R regardless of input case.
func splitReviewExpr(s string) (base, suffix string) {
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			continue
		}
		return "R" + s[1:i], s[i:]
	}
	return "R" + s[1:], ""
}
