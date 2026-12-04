// Package pickop implements `gs pick`: apply commits from anywhere (another
// branch, a landed review) onto the current stack, recording each one
// through the same path as `gs commit` (commitop), so the repo's commit
// hooks run and the manifest is remapped. At the top of the stack each pick
// extends the top review; at a lower review's tip it is inserted into that
// review's slice and the reviews above are restacked, as `gs commit`
// mid-stack does.
//
// A pick that stops (a conflict, a refusing hook, a conflicted restack)
// persists its state in gsstate; `gs pick --continue` finishes it and
// `gs pick --abort` puts the branch, HEAD and manifest back as they were
// before the first commit was picked.
package pickop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Opts configures Start.
type Opts struct {
	Workdir string
	// Revs are the commits to pick, as git revisions; an A..B range picks
	// every commit in it, oldest first.
	Revs []string
	// RecordOrigin is -x: append "(cherry picked from commit <sha>)" to
	// each message.
	RecordOrigin bool
	// NoVerify skips the pre-commit and commit-msg hooks, as gs commit
	// --no-verify does.
	NoVerify bool
	Stdout   io.Writer
}

// Result describes a finished pick.
type Result struct {
	// Picked lists each recorded pick, in order: From is the picked commit,
	// SHA the commit it became.
	Picked []gsstate.PickedCommit
	// Skipped lists picks whose change was already on the stack.
	Skipped []string
	// Last is the commit result of the last recorded pick (nil when every
	// pick was skipped): which review it joined, and whether HEAD was on
	// the branch.
	Last *commitop.Result
	// Emptied names the reviews the picks left with no change of their own.
	Emptied []string
}

// Start picks opts.Revs onto HEAD. The caller has already run the repo
// state gate (no paused operation, no bisect, HEAD at a review tip or the
// branch tip).
func Start(ctx context.Context, opts Opts) (*Result, error) {
	wd := opts.Workdir
	if len(opts.Revs) == 0 {
		return nil, errors.New("usage: gs pick [-x] <rev>...   (or --continue / --abort)")
	}
	if dirty, err := trackedChanges(ctx, wd); err != nil {
		return nil, err
	} else if dirty {
		return nil, repostate.CodedRecoveryErr("uncommitted_changes",
			"uncommitted changes: gs pick applies commits onto a clean tree",
			"gs add <files> && gs commit -m \"...\"   (or git stash them first)")
	}
	commits, err := resolveCommits(ctx, wd, opts.Revs)
	if err != nil {
		return nil, err
	}
	snap, err := snapshot(ctx, wd)
	if err != nil {
		return nil, err
	}
	snap.Commits = commits
	snap.RecordOrigin = opts.RecordOrigin
	snap.NoVerify = opts.NoVerify
	return run(ctx, wd, snap, &Result{}, opts.Stdout)
}

// snapshot records where the branch, HEAD and manifest stand before the
// first pick. Detached, HEAD must be a review's tip: that is the review
// the picks are inserted into.
func snapshot(ctx context.Context, wd string) (*gsstate.PickSnapshot, error) {
	head, err := gitOut(ctx, wd, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("rev-parse HEAD: %w", err)
	}
	snap := &gsstate.PickSnapshot{OrigHead: head}
	if branch, berr := gitOut(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); berr == nil && branch != "" {
		snap.Branch, snap.OrigAttached, snap.OrigBranchTip = branch, true, head
	} else {
		snap.Branch, _ = manifest.LoadLastBranch(wd)
		if snap.Branch == "" {
			return nil, repostate.RecoveryErr("HEAD is detached and not in a recognized stack", "gs top   (or gs checkout R<n>)")
		}
		if snap.OrigBranchTip, err = gitOut(ctx, wd, "rev-parse", "refs/heads/"+snap.Branch); err != nil {
			return nil, fmt.Errorf("rev-parse %s: %w", snap.Branch, err)
		}
	}
	m, err := manifest.LoadForBranch(wd, snap.Branch)
	switch {
	case errors.Is(err, manifest.ErrNotFound):
	case err != nil:
		return nil, err
	default:
		body, merr := manifest.MarshalBlob(m)
		if merr != nil {
			return nil, merr
		}
		snap.Manifest = &gsstate.ManifestSnapshot{Body: body}
	}
	if !snap.OrigAttached && !atReviewTip(m, head) {
		return nil, repostate.RecoveryErr("HEAD is detached and not at a review's tip", "gs top   (or gs checkout R<n>)")
	}
	return snap, nil
}

func atReviewTip(m *manifest.Manifest, head string) bool {
	if m == nil {
		return false
	}
	for _, r := range m.Reviews {
		if r.TipSHA == head {
			return true
		}
	}
	return false
}

// run applies and records snap.Commits[snap.Done:]. Any stop persists the
// pick so --continue or --abort can settle it.
func run(ctx context.Context, wd string, snap *gsstate.PickSnapshot, res *Result, w io.Writer) (*Result, error) {
	for snap.Done < len(snap.Commits) {
		sha := snap.Commits[snap.Done]
		if !snap.Applied {
			if err := apply(ctx, wd, sha); err != nil {
				return res, stop(ctx, wd, snap, err)
			}
			snap.Applied = true
		}
		err := record(ctx, wd, snap, res, w)
		res.Picked, res.Skipped = snap.Picked, snap.Skipped
		if err != nil {
			return res, err
		}
	}
	_ = gsstate.Delete(wd)
	return res, nil
}

// errConflict is apply's conflict: the commit is applied with conflict
// markers in the files it could not merge.
type errConflict struct {
	sha   string
	paths []string
}

func (e *errConflict) Error() string {
	return fmt.Sprintf("picking %s hit a conflict in %s", short(e.sha), strings.Join(e.paths, ", "))
}

// apply puts sha's change into the index and working tree without
// committing. git's own cherry-pick state is cleared at once: gs records
// the commit, and a raw `git cherry-pick --continue` must not.
func apply(ctx context.Context, wd, sha string) error {
	err := gitRun(ctx, wd, "cherry-pick", "--no-commit", sha)
	_ = gitRun(ctx, wd, "cherry-pick", "--quit")
	_ = gitRun(ctx, wd, "update-ref", "-d", "CHERRY_PICK_HEAD")
	if err == nil {
		return nil
	}
	if paths, perr := unmergedPaths(ctx, wd); perr == nil && len(paths) > 0 {
		return &errConflict{sha: sha, paths: paths}
	}
	return err
}

// stop handles an apply that did not go through. A conflict pauses for
// the author to resolve. Any other failure on the very first pick leaves
// nothing behind; later, it pauses too, since the picks before it are
// already recorded.
func stop(ctx context.Context, wd string, snap *gsstate.PickSnapshot, err error) error {
	var conflict *errConflict
	if errors.As(err, &conflict) {
		snap.Applied = true
		if perr := pause(wd, snap); perr != nil {
			return perr
		}
		return repostate.CodedRecoveryErr("pick_conflict", err.Error(),
			"resolve the conflicts, gs add <files>, then gs pick --continue   (or 'gs pick --abort' to discard)")
	}
	if snap.Done == 0 {
		_ = restore(ctx, wd, snap)
		_ = gsstate.Delete(wd)
		return fmt.Errorf("pick %s: %w; nothing was changed", short(snap.Commits[snap.Done]), err)
	}
	if perr := pause(wd, snap); perr != nil {
		return perr
	}
	return repostate.CodedRecoveryErr("pick_in_progress",
		fmt.Sprintf("pick %s: %v", short(snap.Commits[snap.Done]), err),
		"fix it, then gs pick --continue   (or 'gs pick --abort' to discard)")
}

// record commits the applied pick through commitop, as gs commit would,
// with the picked commit's author and message.
func record(ctx context.Context, wd string, snap *gsstate.PickSnapshot, res *Result, w io.Writer) error {
	sha := snap.Commits[snap.Done]
	msg, author, err := origin(ctx, wd, sha)
	if err != nil {
		return err
	}
	if snap.RecordOrigin {
		msg = withOrigin(msg, sha)
	}
	hooks := commithooks.All
	if snap.NoVerify {
		hooks = commithooks.NoVerify
	}
	cres, err := commitop.Commit(ctx, commitop.Opts{Workdir: wd, Message: msg, Author: author, Hooks: hooks})
	switch {
	case errors.Is(err, commitop.ErrNoStagedChanges):
		// Its change is already here (or the resolution dropped it), as
		// git cherry-pick's "now empty" case: nothing to record.
		snap.Skipped = append(snap.Skipped, sha)
		snap.Done++
		snap.Applied = false
		fmt.Fprintf(w, "skipped %s: its change is already on the stack\n", short(sha))
		return nil
	case errors.Is(err, commitop.ErrRebaseConflict):
		// The pick is recorded; the restack of the reviews above it
		// stopped. commitop saved its own state: add the pick's to it.
		snap.Picked = append(snap.Picked, gsstate.PickedCommit{From: sha, SHA: cres.NewSHA})
		snap.Done++
		snap.Applied = false
		if perr := attachToRestack(wd, snap); perr != nil {
			return perr
		}
		return repostate.CodedRecoveryErr("rebase_conflict",
			fmt.Sprintf("picked %s as %s, but restacking the reviews above it hit a conflict", short(sha), short(cres.NewSHA)),
			"resolve the conflicts, gs add <files>, then gs pick --continue   (or 'gs pick --abort' to discard the whole pick)")
	case err != nil:
		// A refusing hook, or the restack's own refusal: the change stays
		// applied for the author to fix and record with --continue.
		if perr := pause(wd, snap); perr != nil {
			return perr
		}
		return repostate.CodedRecoveryErr("pick_in_progress",
			fmt.Sprintf("pick %s: %v", short(sha), err),
			"fix it, gs add <files>, then gs pick --continue   (or 'gs pick --abort' to discard)")
	}
	snap.Picked = append(snap.Picked, gsstate.PickedCommit{From: sha, SHA: cres.NewSHA})
	res.Last = cres
	res.Emptied = appendNew(res.Emptied, cres.Emptied)
	snap.Done++
	snap.Applied = false
	fmt.Fprintf(w, "picked %s as %s  %s\n", short(sha), short(cres.NewSHA), render.SafeLine(subject(msg)))
	return nil
}

// pause persists a pick stopped before it recorded Commits[Done].
func pause(wd string, snap *gsstate.PickSnapshot) error {
	return gsstate.Write(wd, &gsstate.State{
		Kind:      gsstate.KindRebaseInProgress,
		Operation: gsstate.OpPick,
		Pick:      snap,
	})
}

// attachToRestack adds the pick to the state commitop saved for the
// restack it paused, so --continue finishes the restack and then the
// remaining picks.
func attachToRestack(wd string, snap *gsstate.PickSnapshot) error {
	st, err := gsstate.Read(wd)
	if err != nil {
		return fmt.Errorf("read the paused restack: %w", err)
	}
	st.Pick = snap
	return gsstate.Write(wd, st)
}

// restore puts the branch, HEAD and manifest back where snap found them,
// dropping whatever the pick applied or recorded. The tree was clean when
// the pick started, so nothing of the author's is lost; untracked files
// stay.
func restore(ctx context.Context, wd string, snap *gsstate.PickSnapshot) error {
	if gsstate.RebaseInProgress(wd) {
		_ = gitRun(ctx, wd, "rebase", "--abort")
	}
	_ = gitRun(ctx, wd, "cherry-pick", "--quit")
	_ = gitRun(ctx, wd, "update-ref", "-d", "CHERRY_PICK_HEAD")
	// Settle a conflicted index first: checkout refuses to move over one.
	if err := gitRun(ctx, wd, "reset", "-q", "--hard"); err != nil {
		return err
	}
	if err := gitRun(ctx, wd, "checkout", "-q", "--detach"); err != nil {
		return err
	}
	if err := gitRun(ctx, wd, "reset", "-q", "--hard", snap.OrigHead); err != nil {
		return err
	}
	if err := gitRun(ctx, wd, "update-ref", "refs/heads/"+snap.Branch, snap.OrigBranchTip); err != nil {
		return err
	}
	if snap.OrigAttached {
		if err := gitRun(ctx, wd, "checkout", "-q", snap.Branch); err != nil {
			return err
		}
	}
	if snap.Manifest != nil && len(snap.Manifest.Body) > 0 {
		m, err := manifest.UnmarshalValid(snap.Manifest.Body)
		if err != nil {
			return fmt.Errorf("restore the manifest: %w", err)
		}
		if err := manifest.Save(wd, m); err != nil {
			return fmt.Errorf("restore the manifest: %w", err)
		}
	}
	return nil
}

// resolveCommits turns revs into the commits to pick, oldest first for a
// range. Merge commits are refused: which parent's change to take is a
// choice gs pick does not make.
func resolveCommits(ctx context.Context, wd string, revs []string) ([]string, error) {
	var commits []string
	for _, rev := range revs {
		if strings.HasPrefix(rev, "-") {
			return nil, fmt.Errorf("gs pick: unknown option %q", rev)
		}
		var shas []string
		if strings.Contains(rev, "..") {
			out, err := gitOut(ctx, wd, "rev-list", "--reverse", rev)
			if err != nil {
				return nil, fmt.Errorf("gs pick: %s is not a commit range", rev)
			}
			shas = strings.Fields(out)
			if len(shas) == 0 {
				return nil, fmt.Errorf("gs pick: %s holds no commits", rev)
			}
		} else {
			sha, err := gitOut(ctx, wd, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
			if err != nil || sha == "" {
				return nil, fmt.Errorf("gs pick: %s is not a commit", rev)
			}
			shas = []string{sha}
		}
		for _, sha := range shas {
			parents, err := gitOut(ctx, wd, "rev-list", "--parents", "-n", "1", sha)
			if err != nil {
				return nil, err
			}
			if len(strings.Fields(parents)) > 2 {
				return nil, fmt.Errorf("gs pick: %s is a merge commit; pick the commits it merged instead", short(sha))
			}
			commits = append(commits, sha)
		}
	}
	return commits, nil
}

// origin reads the message and author of the commit being picked.
func origin(ctx context.Context, wd, sha string) (string, *commitop.Author, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "log", "-1", "--date=raw", "--format=%an%x00%ae%x00%ad%x00%B", sha).Output()
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", short(sha), err)
	}
	parts := strings.SplitN(string(out), "\x00", 4)
	if len(parts) != 4 {
		return "", nil, fmt.Errorf("read %s: unexpected log output", short(sha))
	}
	msg := strings.TrimSpace(parts[3])
	if msg == "" {
		return "", nil, fmt.Errorf("%s has an empty message", short(sha))
	}
	return msg, &commitop.Author{Name: parts[0], Email: parts[1], Date: parts[2]}, nil
}

var trailerLine = regexp.MustCompile(`^[A-Za-z0-9-]+: |^\(cherry picked from commit [0-9a-f]+\)$`)

// withOrigin appends git cherry-pick -x's line to msg: on its own paragraph,
// or straight under a closing trailer block, as git places it.
func withOrigin(msg, sha string) string {
	line := "(cherry picked from commit " + sha + ")"
	paras := strings.Split(msg, "\n\n")
	last := paras[len(paras)-1]
	if len(paras) > 1 && allMatch(strings.Split(last, "\n"), trailerLine) {
		return msg + "\n" + line
	}
	return msg + "\n\n" + line
}

func allMatch(lines []string, re *regexp.Regexp) bool {
	for _, l := range lines {
		if !re.MatchString(l) {
			return false
		}
	}
	return len(lines) > 0
}

func subject(msg string) string {
	s, _, _ := strings.Cut(msg, "\n")
	return s
}

func appendNew(dst, add []string) []string {
	for _, id := range add {
		found := false
		for _, have := range dst {
			found = found || have == id
		}
		if !found {
			dst = append(dst, id)
		}
	}
	return dst
}

// trackedChanges reports staged or unstaged changes to tracked files.
// Untracked files do not count: a pick writes only what it applies.
func trackedChanges(ctx context.Context, wd string) (bool, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		return false, fmt.Errorf("git status: %w", err)
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

func unmergedPaths(ctx context.Context, wd string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "diff", "--name-only", "-z", "--diff-filter=U").Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --diff-filter=U: %w", err)
	}
	return gitcmd.SplitZ(out), nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func gitOut(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitRun runs the git commands that move HEAD, the index and the branch
// with every hook off and no editor, surfacing git's output on failure.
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
