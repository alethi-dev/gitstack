package mirrorgit

import (
	"context"
	"sort"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// Per-branch prune outcomes.
const (
	PruneDeleted       = "deleted"              // removed from the bare repo and GitHub
	PruneDeletedLocal  = "deleted-local"        // removed from the bare repo; absent on GitHub
	PruneKeptNotMerged = "kept-not-merged"      // neither an ancestor of the default branch nor landed on it by content
	PruneKeptProtected = "kept-protected"       // default branch, or excluded by opts.Protected
	PruneKeptPolicy    = "kept-policy"          // excluded by opts.PolicyKeep (the repo's [prune] keep globs)
	PruneKeptDiverged  = "kept-github-diverged" // merged here, but GitHub holds the branch at another commit
	PruneError         = "error"
)

// How PruneMerged found a branch merged (PruneAction.MergedBy).
const (
	MergedByAncestor = "ancestor" // its tip is an ancestor of the default branch
	MergedByContent  = "content"  // its changes landed as other commits (squash or rebase merge)
	// MergedByPullRequest: the tip is a stale copy of a merged GitHub PR's
	// branch (the mirror missed the PR's last pushes), and that PR's head
	// landed by content.
	MergedByPullRequest = "pull-request"
)

// PruneAction is the outcome PruneMerged computed for one branch.
type PruneAction struct {
	Branch    string `json:"branch"`
	Merged    bool   `json:"merged"`
	OnGitHub  bool   `json:"on_github"`
	Protected bool   `json:"protected"`
	// MergedBy says how a merged branch was found merged: MergedByAncestor,
	// MergedByContent, or MergedByPullRequest. Empty when not merged (or
	// protected, which skips the check).
	MergedBy string `json:"merged_by,omitempty"`
	// LandedAt is the default-branch commit holding the changes of a branch
	// merged by content (or of its PR's head), normally the squash commit.
	LandedAt string `json:"landed_at,omitempty"`
	// PullRequest is the GitHub PR number of a MergedByPullRequest branch.
	PullRequest int    `json:"pull_request,omitempty"`
	Action      string `json:"action"`
	Error       string `json:"error,omitempty"`
}

// PruneOptions tunes a PruneMerged run.
type PruneOptions struct {
	// Protected reports whether a branch must never be deleted, on top of the
	// default branch (which is always protected).
	Protected func(branch string) bool
	// PolicyKeep reports whether the repo's own policy keeps a branch. It
	// protects like Protected, but the branch reports PruneKeptPolicy, so
	// the plan can say why it survived.
	PolicyKeep func(branch string) bool
	// MergedPullRequests maps a branch name to the merged GitHub PRs whose
	// head branch had that name. It only nominates candidates for the
	// stale-copy check (see landedViaPullRequests), which proves the rest
	// from git, so a wrong or fork entry can cost a fetch but never a branch.
	MergedPullRequests map[string][]int
	// DryRun computes the plan without deleting anything.
	DryRun bool
}

// PruneReport is the per-branch result of a prune, sorted by branch name.
type PruneReport struct {
	Actions []PruneAction `json:"actions"`
}

// PruneMerged deletes branches merged into defaultBranch from both the bare
// repo and GitHub. A branch is merged when its tip is an ancestor of the
// default tip, when its changes landed there by content (a squash or rebase
// merge rewrote its commits; see landedByContent), or when it is a stale copy
// of a merged PR's branch whose head landed (see landedViaPullRequests). The
// default branch and any branch opts.Protected or opts.PolicyKeep reports
// are never touched.
// remote is a push URL (credentials embedded) or a local path.
func PruneMerged(ctx context.Context, bare, remote, defaultBranch string, opts PruneOptions) (PruneReport, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return PruneReport{}, err
	}
	defaultTip, err := gitOut(ctx, bare, "rev-parse", "refs/heads/"+defaultBranch)
	if err != nil {
		return PruneReport{}, err
	}
	local, err := refMap(ctx, bare, "refs/heads/")
	if err != nil {
		return PruneReport{}, err
	}
	gh, err := RemoteHeads(ctx, bare, remote)
	if err != nil {
		return PruneReport{}, err
	}

	names := make([]string, 0, len(local))
	for b := range local {
		names = append(names, b)
	}
	sort.Strings(names)

	// Decide every branch first, so the stale-copy check below can fetch the
	// PR heads it needs in one round trip; delete afterwards.
	acts := make([]PruneAction, 0, len(names))
	stale := map[string]string{} // not merged, but named as a merged PR's head
	policyKept := map[string]bool{}
	for _, b := range names {
		act := PruneAction{Branch: b, OnGitHub: gh[b] != ""}
		policyKept[b] = b != defaultBranch && opts.PolicyKeep != nil && opts.PolicyKeep(b)
		act.Protected = b == defaultBranch || policyKept[b] || (opts.Protected != nil && opts.Protected(b))
		if !act.Protected {
			merged, err := isAncestor(ctx, bare, local[b], defaultTip)
			if err != nil {
				return PruneReport{}, err
			}
			if merged {
				act.Merged, act.MergedBy = true, MergedByAncestor
			} else {
				// A squash merge rewrites the commits, so ancestry misses it;
				// check whether the branch's changes landed by content.
				landedAt, err := landedByContent(ctx, bare, local[b], defaultTip)
				if err != nil {
					return PruneReport{}, err
				}
				if landedAt != "" {
					act.Merged, act.MergedBy, act.LandedAt = true, MergedByContent, landedAt
				} else if len(opts.MergedPullRequests[b]) > 0 {
					stale[b] = local[b]
				}
			}
		}
		acts = append(acts, act)
	}

	lands, err := landedViaPullRequests(ctx, bare, remote, defaultTip, stale, opts.MergedPullRequests)
	if err != nil {
		return PruneReport{}, err
	}

	rep := PruneReport{Actions: acts}
	for i := range rep.Actions {
		act := &rep.Actions[i]
		b := act.Branch
		if l, ok := lands[b]; ok {
			act.Merged, act.MergedBy, act.PullRequest, act.LandedAt = true, MergedByPullRequest, l.number, l.landedAt
		}
		switch {
		case policyKept[b]:
			act.Action = PruneKeptPolicy
		case act.Protected:
			act.Action = PruneKeptProtected
		case !act.Merged:
			act.Action = PruneKeptNotMerged
		case act.OnGitHub && gh[b] != local[b]:
			// Only the bare repo's tip was checked; GitHub's may carry work
			// the mirror never pulled. (deleteBranch's lease would refuse the
			// push anyway; deciding here keeps the dry run honest.)
			act.Action = PruneKeptDiverged
		default:
			act.Action = PruneDeleted
			if !act.OnGitHub {
				act.Action = PruneDeletedLocal
			}
			if !opts.DryRun {
				if err := deleteBranch(ctx, bare, remote, b, local[b], act.OnGitHub); err != nil {
					act.Action = PruneError
					act.Error = err.Error()
				}
			}
		}
	}
	return rep, nil
}

// deleteBranch removes a branch from GitHub first (so a protected-branch refusal
// leaves the bare repo's copy intact and the two sides stay consistent), then
// from the bare repo. Both deletes are conditional on tip, the SHA the merge
// check saw: a GitHub branch at another commit (work the mirror has not pulled)
// is refused by the lease, and a bare-repo branch that moved since the check is
// refused by update-ref's old-value guard, so prune never drops commits it did
// not check.
func deleteBranch(ctx context.Context, bare, remote, branch, tip string, onGitHub bool) error {
	ref := "refs/heads/" + branch
	if onGitHub {
		// pushRef's delete path is an unconditional push; prune needs the
		// lease, so it builds the push itself. PruneMerged validated remote.
		if _, err := gitNetOut(ctx, bare, "push", "--force-with-lease="+ref+":"+tip, remote, ":"+ref); err != nil {
			return err
		}
	}
	_, err := gitOut(ctx, bare, "update-ref", "-d", ref, tip)
	return err
}
