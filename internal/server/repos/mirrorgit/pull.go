package mirrorgit

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// incomingRefPrefix is the tracking namespace PullFromGitHub fetches GitHub
// heads into before deciding whether (and how) to advance refs/heads/*.
const incomingRefPrefix = "refs/gitstack/github-incoming/"

// Per-branch pull outcomes.
const (
	PullUpToDate    = "up-to-date"
	PullFastForward = "pull-ff" // GitHub ahead; local advanced
	PullCreated     = "created" // branch only on GitHub; created locally
	PullForced      = "forced"  // divergent; local overwritten (opts.Force)
	PullDivergent   = "skipped-divergent"
	PullLocalAhead  = "local-ahead" // local ahead of GitHub; left (pull-only)
	PullLocalOnly   = "local-only"  // branch only in GitStack; left
	PullHeld        = "held"        // GitHub's tip changes HoldPaths; left (opts.HoldBranch)
)

// BranchAction is the outcome PullFromGitHub computed for one branch.
type BranchAction struct {
	Branch string `json:"branch"`
	Local  string `json:"local,omitempty"`  // local tip before the action ("" if absent)
	GitHub string `json:"github,omitempty"` // GitHub tip ("" if absent)
	Action string `json:"action"`
}

// PullOptions tunes a PullFromGitHub run.
type PullOptions struct {
	// Branches restricts the sync to these short branch names; empty = all
	// GitHub branches.
	Branches []string
	// Force names branches whose local ref should be set to GitHub's tip
	// even when the two have diverged or GitHub is behind (a rollback).
	Force map[string]bool
	// DryRun computes the per-branch plan without mutating any ref.
	DryRun bool
	// HoldBranch is a branch that never moves to a GitHub tip whose
	// HoldPaths differ from its own: it is reported PullHeld and left. The
	// caller names the default branch here, whose landing policy and owner
	// grants change only by an owner-approved review on GitStack.
	HoldBranch string
	HoldPaths  []string
}

// PullReport is the per-branch result of a pull, sorted by branch name.
type PullReport struct {
	Actions []BranchAction `json:"actions"`
}

// PullFromGitHub fetches GitHub's branch tips into bare and advances local
// refs/heads/* toward them, fast-forward only. It never rewinds, deletes, or
// pushes to GitHub; a divergent branch is reported and left untouched unless
// named in opts.Force. remote is a fetch URL (credentials embedded) or a local
// path. It is the inbound counterpart to Mirror's outbound push.
func PullFromGitHub(ctx context.Context, bare, remote string, opts PullOptions) (PullReport, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return PullReport{}, err
	}
	// 1) Fetch GitHub heads into the tracking namespace (brings objects too).
	// --no-tags: git would otherwise create the tags that point into the
	// fetched commits, dry run or not, and with no say in a conflict. Tags
	// come in through PullTags only.
	if len(opts.Branches) > 0 {
		args := []string{"--no-tags", remote}
		for _, b := range opts.Branches {
			args = append(args, "+refs/heads/"+b+":"+incomingRefPrefix+b)
		}
		if err := Fetch(ctx, bare, args...); err != nil {
			return PullReport{}, err
		}
	} else if err := Fetch(ctx, bare, "--no-tags", remote, "+refs/heads/*:"+incomingRefPrefix+"*"); err != nil {
		return PullReport{}, err
	}
	defer cleanupIncoming(ctx, bare)

	github, err := refMap(ctx, bare, incomingRefPrefix)
	if err != nil {
		return PullReport{}, err
	}
	local, err := refMap(ctx, bare, "refs/heads/")
	if err != nil {
		return PullReport{}, err
	}

	// 2) Decide per branch, then apply.
	acts, err := planPull(ctx, bare, pullNames(ctx, bare, github, local, opts), github, local, opts)
	if err != nil {
		return PullReport{}, err
	}
	for _, a := range acts {
		old := ""
		switch a.Action {
		case PullFastForward:
			old = a.Local
		case PullCreated, PullForced:
		default:
			continue
		}
		if err := applyRef(ctx, bare, a.Branch, a.GitHub, old, opts.DryRun); err != nil {
			return PullReport{}, err
		}
	}
	return PullReport{Actions: acts}, nil
}

// PullWouldKeep reports what PullFromGitHub would, given GitHub's branch
// tips (RemoteHeads), when that pull would move no branch. It only reads
// bare, so a caller can ask it before taking the repo's write lock. ok is
// false when a branch would move, or when deciding needs a commit bare does
// not have: the pull must run.
func PullWouldKeep(ctx context.Context, bare string, github map[string]string, opts PullOptions) (_ PullReport, ok bool, _ error) {
	local, err := refMap(ctx, bare, "refs/heads/")
	if err != nil {
		return PullReport{}, false, err
	}
	names := pullNames(ctx, bare, github, local, opts)
	for _, b := range names {
		gh, hasGH := github[b]
		loc, hasLoc := local[b]
		if !hasGH || loc == gh {
			continue
		}
		if !hasLoc || !hasCommit(ctx, bare, gh) {
			return PullReport{}, false, nil
		}
	}
	acts, err := planPull(ctx, bare, names, github, local, opts)
	if err != nil {
		return PullReport{}, false, err
	}
	for _, a := range acts {
		switch a.Action {
		case PullCreated, PullFastForward, PullForced:
			return PullReport{}, false, nil
		}
	}
	return PullReport{Actions: acts}, true, nil
}

// hasCommit reports whether bare holds commit sha.
func hasCommit(ctx context.Context, bare, sha string) bool {
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-e", sha+"^{commit}").Run() == nil
}

// Known returns which of the objects shas bare holds.
func Known(ctx context.Context, bare string, shas []string) (map[string]bool, error) {
	out := make(map[string]bool, len(shas))
	if len(shas) == 0 {
		return out, nil
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "--batch-check=%(objectname)")
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")
	list, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cat-file --batch-check: %w", err)
	}
	for line := range strings.Lines(string(list)) {
		if sha := strings.TrimSpace(line); !strings.HasSuffix(sha, " missing") {
			out[sha] = true
		}
	}
	return out, nil
}

// pullNames is the branches a pull reports on, sorted: those on either side
// that opts asks for and that a pull may touch.
func pullNames(ctx context.Context, bare string, github, local map[string]string, opts PullOptions) []string {
	want := map[string]bool{}
	for _, b := range opts.Branches {
		want[b] = true
	}
	// CI request branches live only on GitHub (see CIBranchPrefix): pulling
	// one back would create it as a user branch on the forge.
	// A branch named like a lane key ("@<ulid>/<branch>") never becomes an
	// owner branch: it would collide with a contributor's lane.
	// A gh-pr/<n> branch on GitHub (one pushed there before the mirror
	// stopped sending them, or made there by hand) never moves or recreates
	// the forge's pull request branch, which only the materializer writes.
	include := func(b string) bool {
		if stackref.IsLaneKey(b) {
			log.WarnContext(ctx, "github pull: skipping a branch whose name starts with @ (reserved for lanes)", "repo", bare, "branch", b)
			return false
		}
		if gitserver.IsPRBranch(b) {
			// The forge's own PR branches are skipped quietly; only one on
			// GitHub is worth a warning.
			if _, onGitHub := github[b]; onGitHub {
				log.WarnContext(ctx, "github pull: skipping a branch under gh-pr/ (reserved for pull requests)", "repo", bare, "branch", b)
			}
			return false
		}
		return !isCIBranch(b) && (len(want) == 0 || want[b])
	}
	seen := map[string]bool{}
	var names []string
	for _, set := range []map[string]string{github, local} {
		for b := range set {
			if !seen[b] {
				seen[b] = true
				if include(b) {
					names = append(names, b)
				}
			}
		}
	}
	sort.Strings(names)
	return names
}

// planPull decides what a pull does with each of names, given both sides'
// tips. It only reads bare, which must hold GitHub's commits.
func planPull(ctx context.Context, bare string, names []string, github, local map[string]string, opts PullOptions) ([]BranchAction, error) {
	var acts []BranchAction
	for _, b := range names {
		gh, hasGH := github[b]
		loc, hasLoc := local[b]
		act := BranchAction{Branch: b, Local: loc, GitHub: gh}
		switch {
		case !hasGH:
			act.Action = PullLocalOnly
		case !hasLoc:
			act.Action = PullCreated
		case loc == gh:
			act.Action = PullUpToDate
		default:
			locAncestor, err := isAncestor(ctx, bare, loc, gh)
			if err != nil {
				return nil, err
			}
			ghAncestor, err := isAncestor(ctx, bare, gh, loc)
			if err != nil {
				return nil, err
			}
			held := false
			if b == opts.HoldBranch && (locAncestor || opts.Force[b]) {
				if held, err = PathsDiffer(ctx, bare, loc, gh, opts.HoldPaths); err != nil {
					return nil, err
				}
			}
			switch {
			case held:
				act.Action = PullHeld
			case locAncestor: // GitHub is strictly ahead: fast-forward local.
				act.Action = PullFastForward
			case opts.Force[b]:
				// Named in Force: take GitHub's version whether the two
				// diverged or GitHub is behind (a rollback done on GitHub).
				act.Action = PullForced
			case ghAncestor: // local is strictly ahead: pull-only leaves it.
				act.Action = PullLocalAhead
			default:
				act.Action = PullDivergent
			}
		}
		acts = append(acts, act)
	}
	return acts, nil
}

func applyRef(ctx context.Context, bare, branch, newSHA, old string, dryRun bool) error {
	if dryRun {
		return nil
	}
	args := []string{"update-ref", "refs/heads/" + branch, newSHA}
	if old != "" {
		args = append(args, old)
	}
	_, err := gitOut(ctx, bare, args...)
	return err
}

func refMap(ctx context.Context, bare, prefix string) (map[string]string, error) {
	out, err := gitOut(ctx, bare, "for-each-ref", "--format=%(refname) %(objectname)", prefix)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Fields(line)
		if len(parts) != 2 {
			continue
		}
		m[strings.TrimPrefix(parts[0], prefix)] = parts[1]
	}
	return m, nil
}

// FetchCommit fetches commit sha from remote by id, without writing any ref.
// GitHub serves a commit still reachable there, which includes a deleted PR
// branch's head via refs/pull/<n>/head. remote is a fetch URL (credentials
// embedded) or a local path.
func FetchCommit(ctx context.Context, bare, remote, sha string) error {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return err
	}
	return Fetch(ctx, bare, "--no-tags", "--no-write-fetch-head", remote, sha)
}

// FetchBranch fetches branch from remote and returns GitHub's tip of it.
// The objects land in bare but no forge branch moves, and the tracking ref
// the fetch writes is gone again on return, so a caller that adopts the tip
// moves a branch onto it under the same repo lock. remote is a fetch URL
// (credentials embedded) or a local path.
func FetchBranch(ctx context.Context, bare, remote, branch string) (string, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return "", err
	}
	if stackref.IsLaneKey(branch) {
		return "", fmt.Errorf("branch %q: names that start with @ are reserved for lanes", branch)
	}
	ref := incomingRefPrefix + branch
	if err := Fetch(ctx, bare, "--no-tags", "--no-write-fetch-head", remote, "+refs/heads/"+branch+":"+ref); err != nil {
		return "", err
	}
	defer func() { _, _ = gitOut(ctx, bare, "update-ref", "-d", ref) }()
	return gitOut(ctx, bare, "rev-parse", "--verify", ref+"^{commit}")
}

// isAncestor reports whether a is an ancestor of b, distinguishing the
// "not an ancestor" exit code (1) from a real git error.
func isAncestor(ctx context.Context, bare, a, b string) (bool, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "merge-base", "--is-ancestor", a, b)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// PathsDiffer reports whether any of paths differs between commits a and b.
// No paths means nothing to compare.
func PathsDiffer(ctx context.Context, bare, a, b string, paths []string) (bool, error) {
	if len(paths) == 0 {
		return false, nil
	}
	args := append([]string{"diff", "--quiet", a, b, "--"}, paths...)
	err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Run()
	if err == nil {
		return false, nil
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return true, nil
	}
	return false, err
}

func cleanupIncoming(ctx context.Context, bare string) {
	m, err := refMap(ctx, bare, incomingRefPrefix)
	if err != nil {
		return
	}
	for b := range m {
		_, _ = gitOut(ctx, bare, "update-ref", "-d", incomingRefPrefix+b)
	}
}
