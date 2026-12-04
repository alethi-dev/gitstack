package landing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// landCommitIdentity is the fallback author/committer identity for land commits
// when the caller-supplied CommitOptions carry no identity.
var landCommitIdentity = gitcmd.Identity{
	AuthorName:     "gitstack-server",
	AuthorEmail:    "server@gitstack",
	CommitterName:  "gitstack-server",
	CommitterEmail: "server@gitstack",
}

// CommitTreeMessageWithOptions builds a commit object pointing at treeSHA with
// parentSHA as the sole parent. Used by the squash-merge land path.
func CommitTreeMessageWithOptions(ctx context.Context, bare, treeSHA, parentSHA, message string, opts gitcmd.CommitOptions) (string, error) {
	return commitTreeWithParents(ctx, bare, treeSHA, message, opts, nil, parentSHA)
}

// commitTreeWithParents writes a commit of treeSHA. The committer is the
// land's identity, stamped now; so is the author unless author is set, which
// keeps a rewritten commit's original author and date.
func commitTreeWithParents(ctx context.Context, bare, treeSHA, message string, opts gitcmd.CommitOptions, author *commitAuthor, parents ...string) (string, error) {
	sub := []string{"commit-tree"}
	sub = append(sub, gitcmd.CommitTreeSignArgs(opts.Signing)...)
	sub = append(sub, treeSHA)
	for _, p := range parents {
		sub = append(sub, "-p", p)
	}
	identity := opts.Identity.WithFallback(landCommitIdentity)
	// Stamp the land commit with the current time for both author and committer.
	// A single value keeps the two dates identical for the same land. (This was
	// once hardcoded to a fixed date, which made every landed commit report that
	// date regardless of when it actually landed.)
	when := time.Now().UTC().Format(time.RFC3339)
	authorName, authorEmail, authorDate := identity.AuthorName, identity.AuthorEmail, when
	if author != nil {
		authorName, authorEmail, authorDate = author.name, author.email, author.date
	}
	// Signing config is passed as -c global options (Config) so explicitly
	// configured signing survives the runner pinning ambient config off; the
	// identity/date variables are the only trusted env additions.
	cmd := gitcmd.Command(ctx, gitcmd.Options{
		GitDir: bare,
		Config: gitcmd.WithSigningConfig(nil, opts.Signing),
		Env: []string{
			"GIT_AUTHOR_NAME=" + authorName,
			"GIT_AUTHOR_EMAIL=" + authorEmail,
			"GIT_AUTHOR_DATE=" + authorDate,
			"GIT_COMMITTER_NAME=" + identity.CommitterName,
			"GIT_COMMITTER_EMAIL=" + identity.CommitterEmail,
			"GIT_COMMITTER_DATE=" + when,
		},
	}, sub...)
	cmd.Stdin = strings.NewReader(message + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("commit-tree: %w\n%s", err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

// ErrRefNotAtOld is UpdateRefCAS's error when the ref was somewhere other
// than the expected old value (or missing): a compare-and-swap that
// definitely lost, with nothing written. Every other error leaves the
// outcome open to a caller that must be exact about it (CommitLandPushing).
var ErrRefNotAtOld = errors.New("ref is not at the expected old value")

// UpdateRefCAS atomically advances ref from expectedOld to newSHA via
// `git update-ref`. Returns a wrapped error if the CAS fails, matching
// ErrRefNotAtOld when git, or under a write lease the commit step, refused
// it because the ref had moved.
func UpdateRefCAS(ctx context.Context, bare, ref, newSHA, expectedOld string) error {
	// Forget a refusal an earlier git command of the operation left
	// unread, so it is not taken for this one's.
	_ = gitcmd.HookRefusal(ctx)
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", ref, newSHA, expectedOld)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// git's own check, under the ref's lock and before any write:
		// "cannot lock ref '<ref>': is at <oid> but expected <old>"; for a
		// missing ref "unable to resolve reference '<ref>'" (git 2.39) or
		// "reference is missing but expected <old>" (later git); and for a
		// create of a ref that exists, "reference already exists".
		if msg := stderr.String(); strings.Contains(msg, "cannot lock ref") &&
			(strings.Contains(msg, "but expected") || strings.Contains(msg, "unable to resolve reference") ||
				strings.Contains(msg, "reference already exists")) {
			return fmt.Errorf("update-ref %s: %w: %w\n%s", ref, ErrRefNotAtOld, err, msg)
		}
		// Under the cloud storage commit step git passed its own check
		// against the cache and the hook refused: git says only "ref
		// updates aborted by hook". The step's reason tells a ref the
		// truth holds elsewhere, refused before anything committed (the
		// same definite loss), from an outcome left open (a lost answer
		// from Postgres, a lost lease).
		if refusal := gitcmd.HookRefusal(ctx); errors.Is(refusal, refstore.ErrRefMoved) {
			return fmt.Errorf("update-ref %s: %w: %w", ref, ErrRefNotAtOld, refusal)
		}
		return fmt.Errorf("update-ref %s: %w\n%s", ref, err, stderr.String())
	}
	return nil
}

// MergeInSliceError is TryRebaseSliceWithOptions's refusal of a slice that
// holds a merge commit (Merge, the newest one).
type MergeInSliceError struct {
	Merge string
}

func (e *MergeInSliceError) Error() string {
	return "the slice holds merge commit " + e.Merge
}

// SliceMerge is the newest merge commit reachable from tip and from none
// of exclude ("" entries are skipped): a merge in the commits a replay of
// the slice would take. "" when they are a straight line.
//
// A review is judged by the diff from its base to its tip, but a replay
// goes commit by commit, and git leaves a merge out and replays every
// commit it brought in. `git merge -s ours <tip> <x>` keeps the reviewed
// tree, so the diff shows nothing new while the replay carries x in. A
// slice with a merge is therefore never replayed (the push and the web
// forms' creates refuse them; this keeps one recorded before from
// landing).
func SliceMerge(ctx context.Context, bare, tip string, exclude ...string) (string, error) {
	args := []string{"rev-list", "--min-parents=2", "--max-count=1", tip}
	for _, e := range exclude {
		if e != "" {
			args = append(args, "^"+e)
		}
	}
	out, err := refs.GitOut(ctx, bare, append(args, "--")...)
	if err != nil {
		return "", fmt.Errorf("list merge commits in %s: %w", tip, err)
	}
	return strings.TrimSpace(out), nil
}

// mergeInReview is the refusal of reviewID, whose slice holds merge.
func mergeInReview(reviewID, merge string) *LandErr {
	return &LandErr{409, "merge_in_review",
		reviewID + " contains merge commit " + shortTip(merge) + ": a review's commits must be a straight line, because landing replays them one by one " +
			"and would carry in commits the merge brought that the review's diff never showed. Rebuild the review without merges and push it again",
		map[string]any{"review_id": reviewID, "merge_sha": merge}}
}

// TryRebaseSliceWithOptions replays the slice (patchset.BaseSHA..patchset.TipSHA) onto
// newBase in a scratch worktree. Returns:
//   - (tip, nil, nil)          on a clean rebase
//   - ("", conflictFiles, nil) on a merge conflict (recoverable; caller decides)
//   - ("", nil, err)           on a hard failure (worktree/git error), or a
//     *MergeInSliceError when the slice holds a merge commit (SliceMerge)
//
// A bottom-of-stack patchset records BaseSHA="". Its slice starts at the
// parent of its first recorded commit; merge-base(tip, newBase) is only the
// fallback. The merge-base is wrong when newBase is another branch (a stack
// retargeted from main to a release branch cut before main moved): it would
// replay main's newer commits onto the release branch with the slice.
func TryRebaseSliceWithOptions(ctx context.Context, bare string, patchset *store.Patchset, newBase string, opts gitcmd.CommitOptions) (string, []string, error) {
	sliceBase := patchset.BaseSHA
	if sliceBase == "" && len(patchset.CommitSHAs) > 0 {
		if parent, err := refs.GitOut(ctx, bare, "rev-parse", "--verify", "--quiet", patchset.CommitSHAs[0]+"^"); err == nil {
			if ok, aerr := GitIsAncestor(ctx, bare, parent, patchset.TipSHA); aerr == nil && ok {
				sliceBase = parent
			}
		}
	}
	if sliceBase == "" {
		mb, err := refs.GitOut(ctx, bare, "merge-base", patchset.TipSHA, newBase)
		if err != nil {
			return "", nil, fmt.Errorf("merge-base resolve: %w", err)
		}
		sliceBase = mb
	}
	if merge, err := SliceMerge(ctx, bare, patchset.TipSHA, sliceBase); err != nil {
		return "", nil, err
	} else if merge != "" {
		return "", nil, &MergeInSliceError{Merge: merge}
	}
	if sliceBase == newBase {
		return patchset.TipSHA, nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "gs-rebase-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Remove(tmpDir); err != nil && !os.IsNotExist(err) {
		return "", nil, err
	}
	addCmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "worktree", "add", "--detach", tmpDir, patchset.TipSHA)
	if out, err := addCmd.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("worktree add: %w\n%s", err, out)
	}
	defer func() {
		// Cleanup must not be tied to a cancelled ctx.
		_ = gitcmd.Command(context.Background(), gitcmd.Options{GitDir: bare}, "worktree", "remove", "--force", tmpDir).Run()
	}()
	identity := opts.Identity.WithFallback(landCommitIdentity)
	// The rebase runs inside the scratch worktree (cmd.Dir=tmpDir); only the
	// commit identity is added on top of the runner's sanitized base env.
	identEnv := []string{
		"GIT_AUTHOR_NAME=" + identity.AuthorName, "GIT_AUTHOR_EMAIL=" + identity.AuthorEmail,
		"GIT_COMMITTER_NAME=" + identity.CommitterName, "GIT_COMMITTER_EMAIL=" + identity.CommitterEmail,
	}
	rebaseSub := []string{"rebase"}
	rebaseSub = append(rebaseSub, gitcmd.RebaseSignArgs(opts.Signing)...)
	rebaseSub = append(rebaseSub, "--onto", newBase, sliceBase, "HEAD")
	rebaseCmd := gitcmd.Command(ctx, gitcmd.Options{
		Dir:    tmpDir,
		Env:    identEnv,
		Config: gitcmd.WithSigningConfig(nil, opts.Signing),
	}, rebaseSub...)
	if out, err := rebaseCmd.CombinedOutput(); err != nil {
		// Determine whether this is a content conflict vs a hard error.
		uCmd := gitcmd.Command(ctx, gitcmd.Options{Dir: tmpDir, Env: identEnv},
			"diff", "--no-ext-diff", "--no-textconv", "--name-only", "-z", "--diff-filter=U")
		uOut, _ := uCmd.Output()
		conflicts := gitcmd.SplitZ(uOut)
		// Abort the rebase IN THE WORKTREE (fixes the cwd bug).
		_ = gitcmd.Command(context.Background(), gitcmd.Options{Dir: tmpDir, Env: identEnv}, "rebase", "--abort").Run()
		if len(conflicts) > 0 {
			return "", conflicts, nil
		}
		return "", nil, fmt.Errorf("rebase --onto %s %s HEAD: %w\n%s", newBase, sliceBase, err, out)
	}
	revParse := gitcmd.Command(ctx, gitcmd.Options{Dir: tmpDir}, "rev-parse", "HEAD")
	out, err := revParse.Output()
	if err != nil {
		return "", nil, fmt.Errorf("rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil, nil
}

// RebaseSliceOntoWithOptions rebases the slice for BuildLandedCommitWithOptions's
// rebase land kind: a conflict is a hard error here (a *landing* review must apply).
func RebaseSliceOntoWithOptions(ctx context.Context, bare string, patchset *store.Patchset, newBase string, opts gitcmd.CommitOptions) (string, error) {
	tip, conflicts, err := TryRebaseSliceWithOptions(ctx, bare, patchset, newBase, opts)
	if err != nil {
		return "", err
	}
	if len(conflicts) > 0 {
		return "", fmt.Errorf("rebase conflict in files: %s", strings.Join(conflicts, ", "))
	}
	return tip, nil
}

// DefaultSquashMessage builds the message used for squash lands when the
// caller does not supply one. Format:
//
//	<Review.title>
//
//	* <subject of slice commit 1>
//	* <subject of slice commit 2>
//	...
//
// If subject lookup fails for a commit (e.g. shallow fetch), that commit is
// skipped silently.
func DefaultSquashMessage(ctx context.Context, bare string, rev *store.Review) string {
	title := rev.Title
	if len(rev.Patchsets) == 0 {
		return title
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	if len(ps.CommitSHAs) == 0 {
		return title
	}
	var subjects []string
	for _, sha := range ps.CommitSHAs {
		out, err := refs.GitOut(ctx, bare, "log", "-1", "--format=%s", sha)
		if err != nil || out == "" {
			continue
		}
		subjects = append(subjects, out)
	}
	if len(subjects) == 0 {
		return title
	}
	var b strings.Builder
	b.WriteString(title)
	b.WriteString("\n\n")
	for _, s := range subjects {
		b.WriteString("* ")
		b.WriteString(s)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// GitIsAncestor reports whether ancestor is an ancestor of (or equal to)
// descendant. Uses `git merge-base --is-ancestor`, which exits 0 for true and
// 1 for false.
func GitIsAncestor(ctx context.Context, bare, ancestor, descendant string) (bool, error) {
	if ancestor == descendant {
		return true, nil
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "merge-base", "--is-ancestor", ancestor, descendant)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor %s %s: %w", ancestor, descendant, err)
}

// buildSquashFromBehind squashes a review whose base has moved past where the
// slice was built. It replays the slice (patchset.BaseSHA..TipSHA) onto
// baseTip with a real three-way rebase, then commits the rebased tip's tree as
// a single squash commit parented on baseTip. reviewURL is the Reviewed-on URL
// for the squash commit ("" for none). Returns:
//   - (sha, nil, nil)          on a clean replay
//   - ("", conflictFiles, nil) on a textual conflict (caller maps to behind_base)
//   - ("", nil, err)           on a hard git failure
//
// Unlike the ancestor fast path (which adopts patchset.TipTreeSHA wholesale),
// this carries the base's newer commits into the landed tree, so a land does
// not silently revert work that reached the base after the slice was pushed.
func buildSquashFromBehind(ctx context.Context, bare string, rev *store.Review, patchset *store.Patchset, baseTip, reqMsg, reviewURL string, opts gitcmd.CommitOptions) (string, []string, error) {
	tip, conflicts, err := TryRebaseSliceWithOptions(ctx, bare, patchset, baseTip, opts)
	if err != nil {
		return "", nil, err
	}
	if len(conflicts) > 0 {
		return "", conflicts, nil
	}
	tree, err := refs.GitOut(ctx, bare, "rev-parse", tip+"^{tree}")
	if err != nil {
		return "", nil, fmt.Errorf("resolve rebased tree for %s: %w", rev.ReviewID, err)
	}
	msg := reqMsg
	if msg == "" {
		msg = DefaultSquashMessage(ctx, bare, rev)
	}
	if reviewURL != "" {
		msg = WithReviewedOn(msg, reviewURL)
	}
	sha, err := CommitTreeMessageWithOptions(ctx, bare, tree, baseTip, msg, opts)
	if err != nil {
		return "", nil, err
	}
	return sha, nil, nil
}

// BuildLandedCommitWithOptions produces the new tip commit for a land based on
// mergeKind (squash or rebase; validate at the caller), with no Reviewed-on
// trailer.
func BuildLandedCommitWithOptions(ctx context.Context, bare string, rev *store.Review, patchset *store.Patchset, baseTip, mergeKind, reqMsg string, opts gitcmd.CommitOptions) (string, error) {
	return buildLandedCommit(ctx, bare, rev, patchset, baseTip, mergeKind, reqMsg, "", opts)
}

// buildLandedCommit is BuildLandedCommitWithOptions with the Reviewed-on URL
// ("" for none). The squash commit the land creates carries it, and so does
// each commit a rebase land rewrites. A rebase land that fast-forwards
// keeps the review's own commits, SHAs and all.
func buildLandedCommit(ctx context.Context, bare string, rev *store.Review, patchset *store.Patchset, baseTip, mergeKind, reqMsg, reviewURL string, opts gitcmd.CommitOptions) (string, error) {
	switch mergeKind {
	case store.MergeKindSquash:
		msg := reqMsg
		if msg == "" {
			msg = DefaultSquashMessage(ctx, bare, rev)
		}
		if reviewURL != "" {
			msg = WithReviewedOn(msg, reviewURL)
		}
		return CommitTreeMessageWithOptions(ctx, bare, patchset.TipTreeSHA, baseTip, msg, opts)
	case store.MergeKindRebase:
		tip, conflicts, err := buildRebaseLand(ctx, bare, patchset, baseTip, reviewURL, opts)
		if err == nil && len(conflicts) > 0 {
			err = fmt.Errorf("rebase conflict in files: %s", strings.Join(conflicts, ", "))
		}
		return tip, err
	default:
		return "", fmt.Errorf("invalid merge_kind %q", mergeKind)
	}
}

// buildRebaseLand replays the slice onto baseTip (the current base, or the
// commit the review below landed as) and gives each commit it rewrote the
// Reviewed-on trailer ("" adds none). A slice already on baseTip
// fast-forwards and keeps its own commits. Returns:
//   - (tip, nil, nil)          on a clean replay
//   - ("", conflictFiles, nil) on a textual conflict (caller maps to behind_base)
//   - ("", nil, err)           on a hard git failure
func buildRebaseLand(ctx context.Context, bare string, patchset *store.Patchset, baseTip, reviewURL string, opts gitcmd.CommitOptions) (string, []string, error) {
	tip, conflicts, err := TryRebaseSliceWithOptions(ctx, bare, patchset, baseTip, opts)
	if err != nil || len(conflicts) > 0 {
		return "", conflicts, err
	}
	if reviewURL == "" || tip == patchset.TipSHA {
		return tip, nil, nil
	}
	sha, err := addReviewedOnToRange(ctx, bare, baseTip, tip, reviewURL, opts)
	if err != nil {
		return "", nil, err
	}
	return sha, nil, nil
}
