// Package commitop implements gs commit (insert) and gs amend (replace)
// with HEAD-position-aware semantics. Both verbs leave HEAD at the new
// commit, the manifest updated, and pending-force / pending-resolves
// sidecars in sync for the next gs push.
package commitop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gs/commithooks"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

const emptyTreeSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// ErrHeadNotInSlice is returned when HEAD is detached at a commit outside any
// review's slice (e.g., at base_branch).
var ErrHeadNotInSlice = errors.New("commitop: HEAD is not in any review's slice")

// ErrRebaseConflict is returned when the downstream rebase fails because
// of a merge conflict; gsstate records the operation so Continue/Abort
// can resume.
var ErrRebaseConflict = errors.New("commitop: rebase conflict, run gs commit|amend --continue|--abort")

// ErrNoStagedChanges is returned when a commit would create an empty commit
// because the index tree matches HEAD. `gs commit` intentionally mirrors git's
// staged-changes model: edits in the working tree need `gs add` first.
var ErrNoStagedChanges = errors.New("no staged changes to commit (run 'gs add <files>' first)")

// Opts is the merged option set for Commit / Amend.
type Opts struct {
	Workdir   string
	Message   string
	NoEdit    bool     // amend only
	Resolves  []string // append to pending-resolves
	NewReview bool     // commit only — caller follows up with POST /reviews/create
	Title     string   // when NewReview
	MergeKind string   // when NewReview
	// Hooks selects the repo's commit hooks this commit runs. The zero value
	// runs none: only gs commit and gs amend, building the commit the user
	// authors, ask for them. Everything else gs commits (restacks, syncs,
	// replays on --continue) runs no hooks, and every git command commitop
	// runs itself keeps hooks off (commithooks.OffArgs).
	Hooks commithooks.Mode
	// Author, when set, authors the new commit (commit only): gs pick keeps
	// the picked commit's author. Nil authors it as the user's git identity.
	Author *Author
}

// Author is a commit's author identity. Date is in git's internal format,
// "<unix seconds> <tz offset>".
type Author struct {
	Name  string
	Email string
	Date  string
}

// Result describes what changed so callers (cmd/gs) can format output.
type Result struct {
	NewSHA      string
	BranchTip   string
	WasAttached bool
	BranchName  string
	ReviewID    string   // review the commit/amend landed in (may be "")
	Rebased     []string // review IDs whose tips moved (RestackOnto)
	// Emptied names the reviews the edit left with no change of their own:
	// everything they changed is now in the reviews below them. Each keeps
	// an empty commit, so it still has a tip; the author retires it.
	Emptied []string
}

// Commit implements `gs commit -m <msg>`. Inserts a new commit as a child of
// HEAD. If HEAD was attached, the branch advances; if detached, the branch's
// downstream commits rebase onto the new commit.
func Commit(ctx context.Context, opts Opts) (*Result, error) {
	return runOp(ctx, opts, false)
}

// Amend implements `gs amend`. Replaces HEAD's commit with a new one whose
// parent is HEAD's parent.
func Amend(ctx context.Context, opts Opts) (*Result, error) {
	return runOp(ctx, opts, true)
}

func runOp(ctx context.Context, opts Opts, amend bool) (*Result, error) {
	attached, branchName, err := headBranch(ctx, opts.Workdir)
	if err != nil {
		return nil, err
	}
	headSHA, err := gitOut(ctx, opts.Workdir, "rev-parse", "HEAD")
	unborn := false
	if err != nil {
		if amend || !attached {
			return nil, err
		}
		unborn = true
	}
	// If detached, derive branch from manifest's last-branch.
	if !attached {
		lb, _ := manifest.LoadLastBranch(opts.Workdir)
		if lb == "" {
			return nil, repostate.RecoveryErr(
				"not in a recognized stack",
				"gs checkout R<n>",
			)
		}
		branchName = lb
	}

	// Manifest snapshot (for Abort). LoadForBranch refuses to act on a
	// manifest written for a different branch — surfacing
	// BranchMismatchError so main.go can translate it into a friendly hint.
	m, err := manifest.LoadForBranch(opts.Workdir, branchName)
	if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return nil, err
	}
	var snapshotBody []byte
	if m != nil {
		snapshotBody, _ = manifest.MarshalBlob(m)
	}

	// For each review, count how many commits sit ABOVE its tip on the
	// branch: higher reviews' commits and any uncovered ones above the top
	// review. After the rebase, the slice content per review is preserved
	// but commit SHAs may change; the new TipSHA for each review is
	// <new branch ref>~<commits_above>. Captured pre-op so we can apply it
	// both inline (this function) and on --continue (gsstate).
	branchRef := headSHA
	if !attached {
		if branchRef, err = gitOut(ctx, opts.Workdir, "rev-parse", "refs/heads/"+branchName); err != nil {
			return nil, err
		}
	}
	commitsAbove, err := CommitsAbove(ctx, opts.Workdir, m, branchRef)
	if err != nil {
		return nil, err
	}
	// Reviews already empty before the edit are not news afterwards.
	wasEmpty := emptiedReviews(ctx, opts.Workdir, m)

	// Identify the review whose tip moves: the one whose tip is HEAD.
	// Attached, HEAD is the branch ref, so that is the top review, or none
	// when uncovered commits sit above it (the new commit joins them).
	// Detached, HEAD must be some review's tip; a HEAD mid-slice returns
	// ErrHeadNotInSlice.
	reviewID := ""
	operatedIdx := -1
	if m != nil {
		for i, row := range m.Reviews {
			if row.TipSHA == headSHA {
				reviewID = row.ReviewID
				operatedIdx = i
			}
		}
		// For detached non-tip case, fall through to ErrHeadNotInSlice when
		// the manifest is non-empty and no row's tip matches.
		if !attached && reviewID == "" && len(m.Reviews) > 0 {
			return nil, ErrHeadNotInSlice
		}
	}

	// For commit (insert), the new commit becomes part of the operated review's
	// slice — bump commits_above by 1 for every review below it. With no
	// operated review (an attached commit on an uncovered tip) it lands above
	// every review. Amend replaces a commit in-place, so counts don't change.
	if !amend && m != nil {
		below := operatedIdx
		if below < 0 {
			below = len(m.Reviews)
		}
		for i := 0; i < below; i++ {
			commitsAbove[m.Reviews[i].ReviewID]++
		}
	}

	msg := opts.Message
	if msg == "" && amend && opts.NoEdit {
		msg, _ = gitOut(ctx, opts.Workdir, "log", "-1", "--format=%B", headSHA)
	}
	if msg == "" {
		return nil, fmt.Errorf("--m message required (use --no-edit on amend to reuse the prior message)")
	}

	// The user's own commit runs the repo's hooks where git commit would:
	// pre-commit before the tree is written, so whatever it stages is
	// committed, and the message hooks once the commit is known to be
	// non-empty. A refusal leaves the index, the tree and the manifest as
	// they are.
	hooks, err := commithooks.New(ctx, opts.Workdir, opts.Hooks)
	if err != nil {
		return nil, err
	}
	if err := hooks.PreCommit(ctx); err != nil {
		return nil, fmt.Errorf("%w; nothing was committed", err)
	}
	// The restack below starts from `reset --hard HEAD`, which would throw
	// away unstaged edits to tracked files, so refuse them up front.
	if !attached {
		if err := exec.CommandContext(ctx, "git", "-C", opts.Workdir, "diff", "--quiet").Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() == 1 {
				return nil, repostate.RecoveryErr(
					"unstaged changes to tracked files would be lost by the restack above this review (a pre-commit hook may have rewritten files without staging them); nothing was committed",
					"gs add <files> and run it again, or git stash them first")
			}
			return nil, fmt.Errorf("git diff: %w", err)
		}
	}

	// Write the new commit object.
	tree, err := gitOut(ctx, opts.Workdir, "write-tree")
	if err != nil {
		return nil, fmt.Errorf("write-tree: %w", err)
	}
	if !amend {
		headTree := emptyTreeSHA
		if !unborn {
			headTree, err = gitOut(ctx, opts.Workdir, "rev-parse", "HEAD^{tree}")
			if err != nil {
				return nil, fmt.Errorf("rev-parse HEAD^{tree}: %w", err)
			}
		}
		if tree == headTree {
			return nil, ErrNoStagedChanges
		}
	}
	parent := headSHA
	if amend {
		parent, err = gitOut(ctx, opts.Workdir, "rev-parse", "HEAD^")
		if err != nil {
			return nil, fmt.Errorf("rev-parse HEAD^: %w", err)
		}
	}
	source, sourceSHA := "message", ""
	if opts.Message == "" {
		source, sourceSHA = "commit", "HEAD"
	}
	if msg, err = hooks.Message(ctx, msg, source, sourceSHA); err != nil {
		return nil, fmt.Errorf("%w; nothing was committed", err)
	}
	newSHA, err := commitTree(ctx, opts.Workdir, tree, parent, msg, opts.Author)
	if err != nil {
		return nil, err
	}

	res := &Result{
		NewSHA: newSHA, BranchTip: newSHA, WasAttached: attached,
		BranchName: branchName, ReviewID: reviewID,
	}

	// Update branch ref + working tree.
	if attached {
		// Fast path: bump branch ref to newSHA, checkout branch (no rebase
		// needed because nothing was on top of HEAD).
		if err := updateRef(ctx, opts.Workdir, "refs/heads/"+branchName, newSHA, headSHA); err != nil {
			return nil, err
		}
		if err := gitRun(ctx, opts.Workdir, "checkout", branchName); err != nil {
			return nil, err
		}
	} else {
		// Detached: rebase downstream branch commits onto the new commit.
		// For amend: old-target = HEAD (the commit being replaced).
		// For commit: old-target = HEAD (the commit before which we insert —
		// children of HEAD get re-parented).
		oldTarget := headSHA
		replayed, err := commitsBetween(ctx, opts.Workdir, oldTarget, branchRef)
		if err != nil {
			return nil, err
		}
		// The user's staged change is now captured in newSHA; clear the index
		// and working tree back to HEAD so `git rebase` doesn't refuse with
		// "index contains uncommitted changes." Untracked files are preserved.
		if err := gitRun(ctx, opts.Workdir, "reset", "--hard", "HEAD"); err != nil {
			return nil, err
		}
		// --empty=keep: a commit above that the edit made empty (everything
		// it changed is now below it) stays as an empty commit. git would
		// drop it, and the positional remap below would then hand every
		// review under it the commit of the review below (issue #314).
		if err := gitRunRebase(ctx, opts.Workdir, "--empty=keep", "--onto", newSHA, oldTarget, branchName); err != nil {
			// Persist gsstate so Continue/Abort can resume.
			snapKind := gsstate.OpCommitInsert
			if amend {
				snapKind = gsstate.OpAmendReplace
			}
			ms := &gsstate.ManifestSnapshot{Body: snapshotBody}
			_ = gsstate.Write(opts.Workdir, &gsstate.State{
				Kind:          gsstate.KindRebaseInProgress,
				Operation:     snapKind,
				NewSHA:        newSHA,
				Manifest:      ms,
				ReviewID:      reviewID,
				BranchName:    branchName,
				WasAttached:   attached,
				CommitsAbove:  commitsAbove,
				Onto:          newSHA,
				Replayed:      replayed,
				OrigBranchTip: branchRef,
				OrigHead:      headSHA,
				// Deliberately NOT appended to the pending-resolves sidecar
				// yet: the operation may still be aborted, and an aborted
				// amend must not resolve its threads. Continue appends them
				// (issue #169).
				Resolves: opts.Resolves,
			})
			return res, ErrRebaseConflict
		}
		bt, err := gitOut(ctx, opts.Workdir, "rev-parse", "refs/heads/"+branchName)
		if err != nil {
			return nil, err
		}
		if err := checkReplayed(ctx, opts.Workdir, newSHA, bt, replayed); err != nil {
			if uerr := unwindReplay(ctx, opts.Workdir, branchName, branchRef, headSHA, newSHA); uerr != nil {
				return nil, repostate.RecoveryErr(
					fmt.Sprintf("%v, and putting the branch back failed (%v); the manifest is unchanged, %s is at %s, and your edit is commit %s", err, uerr, branchName, bt, newSHA),
					"gs sync --take-remote   (the server's stack; your local commits are kept under refs/gitstack/backup/)",
				)
			}
			return nil, repostate.RecoveryErr(
				err.Error()+"; nothing was changed and your edit is still staged",
				"gs stack --commits   (check the stack, then run it again)",
			)
		}
		if err := gitRun(ctx, opts.Workdir, "checkout", newSHA); err != nil {
			return nil, err
		}
		res.BranchTip = bt
	}

	// Update manifest. After the rebase (or fast-forward in the attached
	// case), each review's new TipSHA is branch_tip~<commits_above[id]>.
	// This handles intermediates whose commits were rewritten by the rebase.
	if m != nil && len(m.Reviews) > 0 {
		if err := RemapManifestTips(ctx, opts.Workdir, m, res.BranchTip, commitsAbove); err != nil {
			return nil, fmt.Errorf("remap tips: %w", err)
		}
		if err := manifest.Save(opts.Workdir, m); err != nil {
			return nil, err
		}
		res.Emptied = newlyEmptied(emptiedReviews(ctx, opts.Workdir, m), wasEmpty)
	}

	// Pending sidecars.
	if !attached || amend {
		// Non-FF rewrite — record force intent.
		if err := manifest.AddPendingForce(opts.Workdir, branchName); err != nil {
			return nil, err
		}
	}
	if len(opts.Resolves) > 0 {
		if err := manifest.AppendPendingResolves(opts.Workdir, opts.Resolves); err != nil {
			return nil, err
		}
	}
	hooks.PostCommit(ctx)
	return res, nil
}

// Continue resumes a paused rebase after the user fixed conflicts.
func Continue(ctx context.Context, workdir string) (*Result, error) {
	st, err := gsstate.Read(workdir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errors.New("nothing to continue (no rebase in progress)")
		}
		return nil, fmt.Errorf("gsstate: %w", err)
	}
	if st == nil || st.Kind != gsstate.KindRebaseInProgress {
		return nil, errors.New("nothing to continue (no rebase in progress)")
	}
	if paths, err := unmergedPaths(ctx, workdir); err != nil {
		return nil, err
	} else if len(paths) > 0 {
		return nil, repostate.RecoveryErr(
			"conflict resolution is not staged: "+strings.Join(paths, ", "),
			"gs add <files> && "+continueCommand(st)+"   (or '"+abortCommand(st)+"' to discard)",
		)
	}
	// The rebase may already be over: a refused Continue below leaves the
	// operation open after git finished, and so does a raw git rebase
	// --continue. Then only the bookkeeping is left to do.
	if gsstate.RebaseInProgress(workdir) {
		if err := keepEmptyResolution(ctx, workdir); err != nil {
			return nil, err
		}
		if err := gitRun(ctx, workdir, "rebase", "--continue"); err != nil {
			return nil, fmt.Errorf("rebase --continue: %w", err)
		}
	}

	res := &Result{
		NewSHA:      st.NewSHA,
		WasAttached: st.WasAttached,
		BranchName:  st.BranchName,
		ReviewID:    st.ReviewID,
	}

	// Apply the manifest update that runOp deferred when the rebase stopped on
	// conflict. Without this, gs stack and gs push would see stale TipSHAs.
	if st.BranchName != "" {
		bt, err := gitOut(ctx, workdir, "rev-parse", "refs/heads/"+st.BranchName)
		if err != nil {
			return res, fmt.Errorf("rev-parse refs/heads/%s: %w", st.BranchName, err)
		}
		res.BranchTip = bt
		if st.Onto != "" {
			if err := checkReplayed(ctx, workdir, st.Onto, bt, st.Replayed); err != nil {
				// Leave the operation open with the manifest as it was:
				// the abort puts the branch back too.
				return res, repostate.RecoveryErr(
					err.Error()+"; the manifest is unchanged",
					abortCommand(st)+"   (puts the branch back as it was, then redo the edit)",
				)
			}
		}
		m, mErr := manifest.Load(workdir)
		if mErr != nil && !errors.Is(mErr, manifest.ErrNotFound) {
			return res, fmt.Errorf("manifest after continue: %w", mErr)
		}
		if m != nil && len(m.Reviews) > 0 && len(st.CommitsAbove) > 0 {
			if err := RemapManifestTips(ctx, workdir, m, bt, st.CommitsAbove); err != nil {
				return res, fmt.Errorf("remap tips after continue: %w", err)
			}
			if err := manifest.Save(workdir, m); err != nil {
				return res, fmt.Errorf("manifest save after continue: %w", err)
			}
			var wasEmpty []string
			if st.Manifest != nil {
				var before manifest.Manifest
				if json.Unmarshal(st.Manifest.Body, &before) == nil {
					wasEmpty = emptiedReviews(ctx, workdir, &before)
				}
			}
			res.Emptied = newlyEmptied(emptiedReviews(ctx, workdir, m), wasEmpty)
		}
		if !st.WasAttached || st.Operation == gsstate.OpAmendReplace || st.Operation == gsstate.OpSyncRestack {
			_ = manifest.AddPendingForce(workdir, st.BranchName)
		}
	}

	// Append the --resolves the interrupted operation carried. runOp defers
	// this until the rebase finishes (an aborted operation must not resolve
	// its threads), so without this step a conflicted mid-stack amend/commit
	// silently dropped them, breaking the documented contract that resolves
	// accumulate across commits/amends and drain on the next push (issue #169).
	if len(st.Resolves) > 0 {
		if err := manifest.AppendPendingResolves(workdir, st.Resolves); err != nil {
			return res, fmt.Errorf("pending-resolves after continue: %w", err)
		}
	}

	_ = gsstate.Delete(workdir)
	return res, nil
}

// Abort restores the pre-op manifest and aborts the rebase.
func Abort(ctx context.Context, workdir string) error {
	st, err := gsstate.Read(workdir)
	if err != nil {
		if os.IsNotExist(err) {
			return errors.New("nothing to abort (no operation in progress)")
		}
		return fmt.Errorf("gsstate: %w", err)
	}
	if st == nil {
		return errors.New("nothing to abort (no operation in progress)")
	}
	if gsstate.RebaseInProgress(workdir) {
		_ = gitRun(ctx, workdir, "rebase", "--abort")
	} else if st.Kind == gsstate.KindRebaseInProgress && st.OrigBranchTip != "" && st.BranchName != "" {
		// The rebase finished (a Continue refused to remap it, or a raw git
		// rebase --continue ended it) and git's own abort is gone: put the
		// branch and HEAD back by hand, as rebase --abort would have.
		if err := restoreBranch(ctx, workdir, st); err != nil {
			return err
		}
	}
	if st.Manifest != nil && len(st.Manifest.Body) > 0 {
		var m manifest.Manifest
		if err := json.Unmarshal(st.Manifest.Body, &m); err == nil {
			_ = manifest.Save(workdir, &m)
		}
	}
	_ = gsstate.Delete(workdir)
	return nil
}

// checkReplayed reports an error unless onto..tip holds exactly want
// commits: the restack kept every commit it replayed, the precondition of
// the positional remap (RemapManifestTips). A rebase that lost one would
// hand every review below it the commit of the review below.
func checkReplayed(ctx context.Context, workdir, onto, tip string, want int) error {
	got, err := commitsBetween(ctx, workdir, onto, tip)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the restack above this edit ended with %d commit(s) where it started with %d, so gs cannot tell which review lost one", got, want)
	}
	return nil
}

// unwindReplay puts runOp's state back after a restack it refused: HEAD
// at headSHA with the user's edit staged again (newSHA's tree over the
// commit the edit was made on), then the branch at its old tip. HEAD is
// detached first, so neither step can move the branch by accident; the
// first failure stops the unwind.
func unwindReplay(ctx context.Context, workdir, branch, branchTip, headSHA, newSHA string) error {
	if err := gitRun(ctx, workdir, "checkout", "-q", "--detach", newSHA); err != nil {
		return err
	}
	if err := gitRun(ctx, workdir, "reset", "--soft", headSHA); err != nil {
		return err
	}
	return updateRef(ctx, workdir, "refs/heads/"+branch, branchTip, "")
}

// keepEmptyResolution commits the paused pick as an empty commit when the
// author resolved its conflict to nothing (the index matches HEAD): what it
// changed is already below it. git rebase --continue drops such a commit
// whatever --empty says, and the review it belonged to would lose its tip.
// It does nothing outside a paused pick or when the resolution changes
// something.
func keepEmptyResolution(ctx context.Context, workdir string) error {
	if _, err := gitOut(ctx, workdir, "rev-parse", "--verify", "--quiet", "REBASE_HEAD"); err != nil {
		return nil
	}
	tree, err := gitOut(ctx, workdir, "write-tree")
	if err != nil {
		return fmt.Errorf("write-tree: %w", err)
	}
	headTree, err := gitOut(ctx, workdir, "rev-parse", "HEAD^{tree}")
	if err != nil || tree != headTree {
		return nil
	}
	if err := gitRun(ctx, workdir, "commit", "--quiet", "--allow-empty", "--no-verify", "-C", "REBASE_HEAD"); err != nil {
		return fmt.Errorf("keep the emptied commit: %w", err)
	}
	return nil
}

// restoreBranch puts the branch back at st.OrigBranchTip and HEAD where the
// operation started (on the branch, or detached at st.OrigHead), for an
// abort after git's rebase is over.
func restoreBranch(ctx context.Context, workdir string, st *gsstate.State) error {
	target := st.OrigHead
	if st.WasAttached || target == "" {
		target = st.OrigBranchTip
	}
	if err := gitRun(ctx, workdir, "checkout", "-q", "--detach"); err != nil {
		return err
	}
	if err := gitRun(ctx, workdir, "reset", "--hard", target); err != nil {
		return err
	}
	if err := updateRef(ctx, workdir, "refs/heads/"+st.BranchName, st.OrigBranchTip, ""); err != nil {
		return err
	}
	if st.WasAttached {
		return gitRun(ctx, workdir, "checkout", "-q", st.BranchName)
	}
	return nil
}

// newlyEmptied is now without the reviews in before.
func newlyEmptied(now, before []string) []string {
	return slices.DeleteFunc(now, func(id string) bool { return slices.Contains(before, id) })
}

// emptiedReviews names the reviews, above the bottom one, whose tip has the
// same tree as the tip below it: they change nothing of their own. The
// bottom review is not checked: an edit can empty it only by undoing its
// own change, which the author did on purpose.
func emptiedReviews(ctx context.Context, workdir string, m *manifest.Manifest) []string {
	if m == nil || len(m.Reviews) < 2 {
		return nil
	}
	args := []string{"rev-parse"}
	for _, r := range m.Reviews {
		args = append(args, r.TipSHA+"^{tree}")
	}
	out, err := gitOut(ctx, workdir, args...)
	if err != nil {
		return nil
	}
	trees := strings.Fields(out)
	if len(trees) != len(m.Reviews) {
		return nil
	}
	var ids []string
	for i := 1; i < len(trees); i++ {
		if trees[i] == trees[i-1] {
			ids = append(ids, m.Reviews[i].ReviewID)
		}
	}
	return ids
}

// commitsBetween returns the count of commits in the range from..to (exclusive
// of from, inclusive of to). Equivalent to `git rev-list --count from..to`.
func commitsBetween(ctx context.Context, workdir, from, to string) (int, error) {
	if from == "" || to == "" || from == to {
		return 0, nil
	}
	out, err := gitOut(ctx, workdir, "rev-list", "--count", "--end-of-options", from+".."+to)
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

// CommitsAbove returns, for each review, how many commits sit above its tip
// up to head (r.TipSHA..head), keyed by review ID. It is the counting half of
// the positional remap convention (see RemapManifestTips): a history rewrite
// that preserves commit count and order keeps these offsets stable, so each
// review's new tip is <new head>~<offset>. head must be the commit the remap
// will walk back from, before the rewrite: the branch ref, which sits above
// m.BranchTip when commits no review covers yet are on top of the stack.
// Counting against m.BranchTip there and walking back from the branch ref
// shifts every review up by the uncovered count. A nil manifest yields an
// empty map.
func CommitsAbove(ctx context.Context, workdir string, m *manifest.Manifest, head string) (map[string]int, error) {
	commitsAbove := map[string]int{}
	if m == nil {
		return commitsAbove, nil
	}
	for _, r := range m.Reviews {
		n, err := commitsBetween(ctx, workdir, r.TipSHA, head)
		if err != nil {
			return nil, fmt.Errorf("count commits above %s: %w", r.ReviewID, err)
		}
		commitsAbove[r.ReviewID] = n
	}
	return commitsAbove, nil
}

// RemapManifestTips updates each review's TipSHA in-place to
// branchTip~<commitsAbove[id]>, and sets m.BranchTip to the top review's
// new tip (below branchTip when uncovered commits sit above the stack).
// Reviews missing from commitsAbove keep their existing TipSHA.
//
// This is the single encoding of the positional remap convention: after a
// history rewrite that preserved the stack's commit count and order, each
// review's new tip is the new branch tip walked back by the number of commits
// that sat above the review's old tip (CommitsAbove). Every restack path arms
// --force-with-lease off it — commit/amend and gs sync's restack here in
// commitop, and gs push's out-of-band-rebase adoption (push.adoptCleanRestack).
//
// The remap is all-or-nothing: every target ref is resolved before any row is
// touched, so on error the manifest is unmodified — no TipSHA changes and
// BranchTip keeps its old value. Callers never see a half-remapped manifest.
func RemapManifestTips(ctx context.Context, workdir string, m *manifest.Manifest, branchTip string, commitsAbove map[string]int) error {
	// Pass 1: resolve every target ref before touching the manifest, so a
	// rev-parse failure on any row leaves m fully unmodified.
	resolved := map[int]string{}
	for i := range m.Reviews {
		n, ok := commitsAbove[m.Reviews[i].ReviewID]
		if !ok {
			continue
		}
		ref := branchTip
		if n > 0 {
			ref = fmt.Sprintf("%s~%d", branchTip, n)
		}
		sha, err := gitOut(ctx, workdir, "rev-parse", ref)
		if err != nil {
			return fmt.Errorf("rev-parse %s: %w", ref, err)
		}
		resolved[i] = sha
	}
	// Pass 2: nothing can fail past this point — apply the resolved SHAs, then
	// move BranchTip last.
	for i, sha := range resolved {
		m.Reviews[i].TipSHA = sha
	}
	m.BranchTip = branchTip
	if n := len(m.Reviews); n > 0 {
		m.BranchTip = m.Reviews[n-1].TipSHA
	}
	return nil
}

// unmergedPaths lists the files with unresolved conflicts, each path as
// it is (-z), not C-quoted.
func unmergedPaths(ctx context.Context, workdir string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "diff", "--name-only", "-z", "--diff-filter=U").Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --diff-filter=U: %w", err)
	}
	return gitcmd.SplitZ(out), nil
}

// continueCommand is the verb that resumes st: a restack paused under a
// gs pick resumes through the pick, which has commits left to apply.
func continueCommand(st *gsstate.State) string {
	if st.Pick != nil {
		return "gs pick --continue"
	}
	switch st.Operation {
	case gsstate.OpSyncRestack:
		return "gs sync --continue"
	case gsstate.OpAmendReplace:
		return "gs amend --continue"
	default:
		return "gs commit --continue"
	}
}

func abortCommand(st *gsstate.State) string {
	if st.Pick != nil {
		return "gs pick --abort"
	}
	switch st.Operation {
	case gsstate.OpSyncRestack:
		return "gs sync --abort"
	case gsstate.OpAmendReplace:
		return "gs amend --abort"
	default:
		return "gs commit --abort"
	}
}

// --- git plumbing -----------------------------------------------------------

func headBranch(ctx context.Context, workdir string) (attached bool, branch string, err error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return false, "", nil
	}
	return true, strings.TrimSpace(string(out)), nil
}

func commitTree(ctx context.Context, workdir, tree, parent, msg string, author *Author) (string, error) {
	args := []string{"-C", workdir, "commit-tree"}
	if localCommitSigningEnabled(ctx, workdir) {
		args = append(args, "-S")
	}
	args = append(args, tree)
	if parent != "" {
		args = append(args, "-p", parent)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	if author != nil {
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME="+author.Name, "GIT_AUTHOR_EMAIL="+author.Email)
		if author.Date != "" {
			cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE=@"+author.Date)
		}
	}
	cmd.Stdin = strings.NewReader(msg + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("commit-tree: %w\n%s", err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

func localCommitSigningEnabled(ctx context.Context, workdir string) bool {
	out, err := gitOut(ctx, workdir, "config", "--bool", "commit.gpgsign")
	return err == nil && strings.EqualFold(strings.TrimSpace(out), "true")
}

func updateRef(ctx context.Context, workdir, ref, newSHA, oldSHA string) error {
	args := []string{"-C", workdir, "update-ref", ref, newSHA}
	if oldSHA != "" {
		args = append(args, oldSHA)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update-ref %s: %w\n%s", ref, err, stderr.String())
	}
	return nil
}

func gitOut(ctx context.Context, workdir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", workdir}, args...)...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitRun runs the git commands that move HEAD, the index and the branch
// (checkout, reset, rebase) with every hook off: gs's own rewrites never run
// the user's hooks, and the rebase that restacks the reviews above an edit
// would otherwise run prepare-commit-msg and post-commit on every commit it
// replays.
func gitRun(ctx context.Context, workdir string, args ...string) error {
	full := append(append([]string{"-C", workdir}, commithooks.OffArgs()...), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(cmd.Environ(), "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(output.String())
		if msg != "" {
			return fmt.Errorf("git %s: %w\n%s", args[0], err, msg)
		}
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	return nil
}

func gitRunRebase(ctx context.Context, workdir string, args ...string) error {
	if localCommitSigningEnabled(ctx, workdir) {
		args = append([]string{"--gpg-sign"}, args...)
	}
	return gitRun(ctx, workdir, append([]string{"rebase"}, args...)...)
}
