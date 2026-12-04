// Package revertop implements `gs revert` (issue #204): a forward-revert of one
// or more landed reviews. It creates a fresh branch off the base tip, reverts
// each review's landed commit, carves one "Revert: <title>" review per commit,
// and pushes — leaving a revert stack the user lands with `gs submit`. Nothing
// rewrites trunk history.
//
// The engine mirrors commitop/syncop: an operation that may pause on a conflict
// (Start), plus Continue and Abort driven by the gsstate record.
package revertop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/review"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/revertplan"
)

// ErrRevertConflict is returned when a `git revert` stops on a merge conflict.
// gsstate records the operation so Continue/Abort can resume or unwind it.
var ErrRevertConflict = errors.New("revertop: revert conflict, run gs revert --continue|--abort")

// Opts configures Start.
type Opts struct {
	Cfg       *config.Config
	RepoName  string
	Workdir   string
	Targets   []Target
	NewBranch string // --as override; "" derives the name from the targets
	Remote    string // default "origin"
	Render    render.Options
	Stdout    io.Writer
}

func (o Opts) remote() string {
	if o.Remote != "" {
		return o.Remote
	}
	return "origin"
}

// Start begins a forward-revert. It validates and orders the targets, creates a
// fresh branch off the fetched base tip, reverts each landed commit newest
// first, carves a "Revert: <title>" review per commit, and pushes. On a
// conflict it persists gsstate and returns ErrRevertConflict.
func Start(ctx context.Context, opts Opts) error {
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	wd := opts.Workdir

	// Preflight: no in-flight gs op, clean tree, and no unpushed carve on the
	// current branch that switching away would strand.
	if err := ensureNoInFlight(ctx, wd); err != nil {
		return err
	}
	if dirty, err := isDirty(ctx, wd); err != nil {
		return err
	} else if dirty {
		return repostate.RecoveryErr("you have uncommitted changes", "commit or stash, then gs revert")
	}
	if cur, err := manifest.Load(wd); err == nil && len(cur.Reviews) > 0 && !repostate.ManifestMirrored(ctx, wd, cur) {
		return repostate.RecoveryErr(
			fmt.Sprintf("the current branch %s has unpushed reviews that switching away would strand", cur.Branch),
			"gs push (publish them) or switch to a clean branch, then gs revert")
	}

	if err := validateTargets(opts.Targets); err != nil {
		return err
	}

	remote := opts.remote()
	base := trunk.DefaultBranch(ctx, wd, remote)
	if err := trunk.Fetch(ctx, wd, remote, base); err != nil {
		return fmt.Errorf("fetch %s/%s: %w", remote, base, err)
	}
	baseTip, err := trunk.RevParse(ctx, wd, "refs/remotes/"+remote+"/"+base)
	if err != nil {
		return err
	}

	// Order targets newest-on-base first; every landed commit must be reachable
	// from the base tip (else it did not land on this base).
	rank, err := historyRank(ctx, wd, baseTip)
	if err != nil {
		return err
	}
	for _, t := range opts.Targets {
		if _, ok := rank[t.LandedSHA]; !ok {
			return fmt.Errorf("%s's landed commit %s is not on %s/%s; cannot revert it here",
				t.ReviewID, short(t.LandedSHA), remote, base)
		}
	}
	targets := orderForRevert(opts.Targets, rank)

	orig, err := captureHead(ctx, wd)
	if err != nil {
		return err
	}
	branchName := opts.NewBranch
	if branchName == "" {
		branchName = deriveBranchName(targets)
	}
	if err := gitRun(ctx, wd, "checkout", "-q", "-b", branchName, baseTip); err != nil {
		return repostate.RecoveryErr(
			fmt.Sprintf("could not create revert branch %s: %v", branchName, err),
			"pick another name with --as <branch>, or delete the existing branch")
	}
	// The manifest slot still holds the previous branch's copy (or nothing).
	// Preflight already refused an unpushed carve, so dropping it is safe: an
	// empty or server-mirrored manifest re-hydrates on switch-back.
	_ = manifest.Clear(wd)

	snap := &gsstate.RevertSnapshot{
		RepoName:         opts.RepoName,
		RevertBranch:     branchName,
		OriginalBranch:   orig.branch,
		OriginalTip:      orig.tip,
		OriginalAttached: orig.attached,
		Targets:          toStateTargets(targets),
	}
	return applyAndFinish(ctx, opts.Cfg, wd, opts.Render, snap, opts.Stdout)
}

// Continue resumes a revert paused on a conflict: it finishes the current
// revert commit, then reverts any remaining targets and carves + pushes.
func Continue(ctx context.Context, cfg *config.Config, wd string, renderOpts render.Options, w io.Writer) error {
	st, _ := gsstate.Read(wd)
	if st == nil || st.Operation != gsstate.OpRevert || st.Revert == nil {
		return repostate.RecoveryErr("no revert to continue", "gs revert <review-id>...")
	}
	if paths, _ := unmergedPaths(ctx, wd); len(paths) > 0 {
		return repostate.RecoveryErr(
			fmt.Sprintf("unresolved conflicts remain in %d file(s)", len(paths)),
			"resolve them, gs add <files>, then gs revert --continue")
	}
	snap := st.Revert
	if err := gitRun(ctx, wd, "revert", "--continue"); err != nil {
		return err
	}
	if snap.Done < len(snap.Targets) {
		if err := wordRangeRevert(ctx, wd, snap.Targets[snap.Done]); err != nil {
			unwind(ctx, wd, snap)
			return err
		}
	}
	sha, err := headSHA(ctx, wd)
	if err != nil {
		return err
	}
	snap.CommitSHAs = append(snap.CommitSHAs, sha)
	snap.Done++
	return applyAndFinish(ctx, cfg, wd, renderOpts, snap, w)
}

// Abort unwinds a paused revert: it aborts the in-progress `git revert`, returns
// to the original branch, and deletes the never-pushed revert branch.
func Abort(ctx context.Context, wd string, w io.Writer) error {
	st, _ := gsstate.Read(wd)
	if st == nil || st.Operation != gsstate.OpRevert || st.Revert == nil {
		return repostate.RecoveryErr("no revert to abort", "gs revert <review-id>...")
	}
	snap := st.Revert
	if gsstate.RevertInProgress(wd) {
		_ = gitRun(ctx, wd, "revert", "--abort")
	}
	if err := unwindBranch(ctx, wd, snap); err != nil {
		return err
	}
	_ = gsstate.Delete(wd)
	fmt.Fprintf(w, "aborted revert; deleted %s and returned to %s\n", snap.RevertBranch, snap.OriginalBranch)
	return nil
}

// applyAndFinish reverts each remaining target in order. On a conflict it
// persists gsstate and returns ErrRevertConflict; on a non-conflict failure it
// unwinds the whole operation. Once every target is reverted it carves the
// reviews and pushes.
func applyAndFinish(ctx context.Context, cfg *config.Config, wd string, renderOpts render.Options, snap *gsstate.RevertSnapshot, w io.Writer) error {
	for snap.Done < len(snap.Targets) {
		t := snap.Targets[snap.Done]
		conflict, err := gitRevertOne(ctx, wd, t)
		if err != nil {
			if conflict {
				if perr := persistPaused(wd, snap); perr != nil {
					return perr
				}
				return repostate.RecoveryErr(
					fmt.Sprintf("reverting %s hit a conflict (later work changed the same lines)", t.ReviewID),
					"resolve, gs add <files>, then gs revert --continue   (or 'gs revert --abort' to discard)")
			}
			// Non-conflict failure: unwind everything so the user is left where
			// they started rather than on a half-built revert branch.
			unwind(ctx, wd, snap)
			return fmt.Errorf("git revert %s (%s): %w", t.ReviewID, short(t.LandedSHA), err)
		}
		if err := wordRangeRevert(ctx, wd, t); err != nil {
			unwind(ctx, wd, snap)
			return err
		}
		sha, herr := headSHA(ctx, wd)
		if herr != nil {
			return herr
		}
		snap.CommitSHAs = append(snap.CommitSHAs, sha)
		snap.Done++
	}
	// All reverts applied — no longer paused.
	_ = gsstate.Delete(wd)
	return carveAndPush(ctx, cfg, wd, renderOpts, snap, w)
}

// carveAndPush uploads the revert commits, carves one review per commit
// (bottom-up), and pushes the manifest. The push→carve→push order matches the
// canonical `gs review create` flow: the server needs the commits before a
// review can reference their SHAs.
func carveAndPush(ctx context.Context, cfg *config.Config, wd string, renderOpts render.Options, snap *gsstate.RevertSnapshot, w io.Writer) error {
	if _, err := push.Push(ctx, push.Opts{Workdir: wd}); err != nil {
		return fmt.Errorf("push revert branch: %w", err)
	}
	for i, sha := range snap.CommitSHAs {
		title := revertplan.ReviewTitle(snap.Targets[i].Title)
		if err := review.Run(ctx, cfg, review.Options{
			Create:       true,
			Range:        sha + "^.." + sha,
			Title:        title,
			RepoName:     snap.RepoName,
			Workdir:      wd,
			SkipPushHint: true,
			Render:       renderOpts,
			Stdout:       w,
		}); err != nil {
			return fmt.Errorf("carve revert review for %s: %w", snap.Targets[i].ReviewID, err)
		}
	}
	if _, err := push.Push(ctx, push.Opts{Workdir: wd}); err != nil {
		return fmt.Errorf("push revert manifest: %w", err)
	}
	fmt.Fprintf(w, "\nreverted %d landed review(s) onto %s:\n", len(snap.CommitSHAs), snap.RevertBranch)
	for i := range snap.CommitSHAs {
		fmt.Fprintf(w, "  Revert: %s  (was %s)\n", render.SafeLine(snap.Targets[i].Title), snap.Targets[i].ReviewID)
	}
	fmt.Fprint(w, "next: gs submit --stack   (after LGTM) to land the revert\n")
	return nil
}

// unwind discards the whole revert after a failure that is not a
// conflict: any in-progress git revert, the revert branch, and the paused
// state, leaving the user where they started.
func unwind(ctx context.Context, wd string, snap *gsstate.RevertSnapshot) {
	_ = gitRun(ctx, wd, "revert", "--abort")
	_ = unwindBranch(ctx, wd, snap)
	_ = gsstate.Delete(wd)
}

func persistPaused(wd string, snap *gsstate.RevertSnapshot) error {
	return gsstate.Write(wd, &gsstate.State{
		Kind:      gsstate.KindRebaseInProgress,
		Operation: gsstate.OpRevert,
		Revert:    snap,
	})
}

// unwindBranch returns to the original checkout and deletes the revert branch
// (unpushed scratch). Used by Abort and the non-conflict failure path.
func unwindBranch(ctx context.Context, wd string, snap *gsstate.RevertSnapshot) error {
	target := snap.OriginalBranch
	if !snap.OriginalAttached || target == "" {
		target = snap.OriginalTip
	}
	if target == "" {
		return nil
	}
	if err := gitRun(ctx, wd, "checkout", "-q", "--force", target); err != nil {
		return fmt.Errorf("return to %s: %w", target, err)
	}
	if snap.RevertBranch != "" {
		_ = gitRun(ctx, wd, "branch", "-D", snap.RevertBranch)
	}
	return nil
}

// gitRevertOne reverts one landed review. A merge-landed commit needs
// mainline 1. A rebase land's range comes off as one commit: git reverts a
// stand-in commit holding the landed top's tree on the range's base (as if
// it had landed as a squash), so conflicts pause and resume exactly as for
// a squash land, and wordRangeRevert then gives the commit its message.
// It returns conflict=true when the revert stopped with unmerged paths
// (recoverable) versus a hard error.
func gitRevertOne(ctx context.Context, wd string, t gsstate.RevertTarget) (conflict bool, err error) {
	args := []string{"revert", "--no-edit"}
	if t.MergeKind == "merge" {
		args = append(args, "-m", "1")
	}
	sha := t.LandedSHA
	if isRange(t) {
		// The range must run down first parents from the top to its base,
		// or the stand-in would undo commits the review never landed.
		if err := gitRun(ctx, wd, "merge-base", "--is-ancestor", t.LandedBaseSHA, t.LandedSHA); err != nil {
			return false, fmt.Errorf("%s's recorded base %s is not below its landed commit %s, so its range cannot be reverted; revert it manually",
				t.ReviewID, short(t.LandedBaseSHA), short(t.LandedSHA))
		}
		sha, err = gitOut(ctx, wd, "commit-tree", "--no-gpg-sign", "-p", t.LandedBaseSHA, "-m", t.Title, t.LandedSHA+"^{tree}")
		if err != nil {
			return false, fmt.Errorf("stand-in commit for %s: %w", t.ReviewID, err)
		}
	}
	args = append(args, sha)
	if err := gitRun(ctx, wd, args...); err != nil {
		if paths, _ := unmergedPaths(ctx, wd); len(paths) > 0 {
			return true, err
		}
		return false, err
	}
	return false, nil
}

// isRange reports whether t's revert undoes a rebase land's range.
func isRange(t gsstate.RevertTarget) bool { return fromStateTarget(t).IsRange() }

// wordRangeRevert gives the commit that reverted a rebase land's range
// (HEAD) the message revertplan.RangeMessage words; any other revert keeps
// git's own.
func wordRangeRevert(ctx context.Context, wd string, t gsstate.RevertTarget) error {
	if !isRange(t) {
		return nil
	}
	if err := gitRun(ctx, wd, "commit", "--amend", "--quiet", "--no-verify", "-m", revertplan.RangeMessage(fromStateTarget(t))); err != nil {
		return fmt.Errorf("word the revert of %s: %w", t.ReviewID, err)
	}
	return nil
}

// historyRank maps every commit reachable from baseTip to its index in
// topological (newest-first) order, so orderForRevert can put the tip-most
// landed commit first.
func historyRank(ctx context.Context, wd, baseTip string) (map[string]int, error) {
	out, err := gitOut(ctx, wd, "rev-list", "--topo-order", baseTip)
	if err != nil {
		return nil, fmt.Errorf("rev-list %s: %w", short(baseTip), err)
	}
	rank := map[string]int{}
	i := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			rank[line] = i
			i++
		}
	}
	return rank, nil
}

type headInfo struct {
	attached bool
	branch   string
	tip      string
}

func captureHead(ctx context.Context, wd string) (headInfo, error) {
	tip, err := gitOut(ctx, wd, "rev-parse", "HEAD")
	if err != nil {
		return headInfo{}, err
	}
	branch, berr := gitOut(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD")
	return headInfo{attached: berr == nil && branch != "", branch: branch, tip: tip}, nil
}

func ensureNoInFlight(ctx context.Context, wd string) error {
	rs, err := repostate.Detect(ctx, repostate.Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		return err
	}
	return rs.MustBeClean()
}

func toStateTargets(ts []Target) []gsstate.RevertTarget {
	out := make([]gsstate.RevertTarget, len(ts))
	for i, t := range ts {
		out[i] = gsstate.RevertTarget{
			ReviewID:      t.ReviewID,
			Title:         t.Title,
			MergeKind:     t.MergeKind,
			LandedSHA:     t.LandedSHA,
			LandedBaseSHA: t.LandedBaseSHA,
		}
	}
	return out
}

func fromStateTarget(t gsstate.RevertTarget) Target {
	return Target{ReviewID: t.ReviewID, Title: t.Title, MergeKind: t.MergeKind, LandedSHA: t.LandedSHA, LandedBaseSHA: t.LandedBaseSHA}
}

// --- git plumbing -----------------------------------------------------------

func gitOut(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitRun runs a git subcommand with the editor disabled so revert/continue
// never blocks on a message prompt, surfacing git's output on failure. Hooks
// are off: a revert is a commit gs builds, not one the user authors.
func gitRun(ctx context.Context, wd string, args ...string) error {
	full := append(append([]string{"-C", wd}, commithooks.OffArgs()...), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(cmd.Environ(), "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(output.String()); msg != "" {
			return fmt.Errorf("git %s: %w\n%s", args[0], err, msg)
		}
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	return nil
}

func headSHA(ctx context.Context, wd string) (string, error) {
	return gitOut(ctx, wd, "rev-parse", "HEAD")
}

func unmergedPaths(ctx context.Context, wd string) ([]string, error) {
	out, err := gitOut(ctx, wd, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

// isDirty reports uncommitted changes to tracked files. Untracked files are
// ignored: the revert loop only writes tracked content.
func isDirty(ctx context.Context, wd string) (bool, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

func short(sha string) string {
	if len(sha) >= 12 {
		return sha[:12]
	}
	return sha
}
