package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// Revert implements gitserver.Stacks: the server half of gs revert. Under
// the repo lock it reverts each target's landed commit in a scratch
// worktree cut from the base tip, newest on the base first (the order gs
// revert uses, revertplan.Order), then creates the branch, one review per
// revert commit and the branch manifest. A conflict refuses with nothing
// written: resolving one needs a checkout, so the refusal points at gs
// revert.
func (st *Stacks) Revert(ctx context.Context, req gitserver.RevertRequest) (_ gitserver.RevertResult, err error) {
	if len(req.Targets) == 0 {
		return gitserver.RevertResult{}, stackErr(409, "not_revertable", revertplan.Validate(nil).Error(), nil)
	}
	// stackref.ValidOwnerBranch refuses a lane key (@<ulid>/x), whose reviews
	// would read as that user's lane stack, and any name the manifest would
	// reject after the branch, pins and reviews were written; check-ref-format
	// still catches what git refuses (a..b, x.lock).
	if req.Branch == "" || req.Branch == req.BaseBranch || stackref.ValidOwnerBranch(req.Branch) != nil || !validBranchName(ctx, req.Branch) {
		return gitserver.RevertResult{}, stackErr(400, "invalid_branch", fmt.Sprintf("%q is not a usable branch name", req.Branch), nil)
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.RevertResult{}, err
	}
	defer st.srv.touchSize(req.Repo, bare)
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.RevertResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.RevertResult{}, internalErr("review_store", err)
	}
	defer h.Close()
	req.Targets, err = rebaseBases(ctx, bare, h, req.Targets)
	if err != nil {
		return gitserver.RevertResult{}, internalErr("revert", err)
	}
	if err := revertplan.Validate(req.Targets); err != nil {
		code := "not_revertable"
		if errors.Is(err, revertplan.ErrBaseUnknown) {
			code = "rebase_base_unknown"
		}
		return gitserver.RevertResult{}, stackErr(409, code, err.Error(), nil)
	}

	if _, err := refs.ReadTip(ctx, bare, "refs/heads/"+req.Branch); err == nil {
		return gitserver.RevertResult{}, stackErr(409, "branch_exists",
			fmt.Sprintf("branch %s already exists; pick another name", req.Branch), map[string]any{"branch": req.Branch})
	} else if !errors.Is(err, refs.ErrNoSuchRef) {
		return gitserver.RevertResult{}, internalErr("revert", err)
	}
	baseTip, err := refs.ReadTip(ctx, bare, "refs/heads/"+req.BaseBranch)
	if err != nil {
		return gitserver.RevertResult{}, internalErr("revert", fmt.Errorf("read %s: %w", req.BaseBranch, err))
	}
	rank, err := historyRank(ctx, bare, baseTip)
	if err != nil {
		return gitserver.RevertResult{}, internalErr("revert", err)
	}
	for _, t := range req.Targets {
		if _, ok := rank[t.LandedSHA]; !ok {
			return gitserver.RevertResult{}, stackErr(409, "not_on_base",
				fmt.Sprintf("%s's landed commit is not on %s", t.ReviewID, req.BaseBranch), map[string]any{"review_id": t.ReviewID})
		}
	}
	targets := revertplan.Order(req.Targets, rank)
	commitOpts, authoredAs, err := st.commitAuthor(ctx, req.ActorULID)
	if err != nil {
		return gitserver.RevertResult{}, internalErr("revert", err)
	}
	commits, conflict, err := revertCommits(ctx, bare, baseTip, targets, commitOpts)
	var empty *emptyRevertErr
	switch {
	case errors.As(err, &empty):
		return gitserver.RevertResult{}, stackErr(409, "nothing_to_revert",
			fmt.Sprintf("%s's changes are already gone from %s; there is nothing to revert", empty.reviewID, req.BaseBranch),
			map[string]any{"review_id": empty.reviewID})
	case err != nil:
		return gitserver.RevertResult{}, internalErr("revert", err)
	case conflict != "":
		ids := make([]string, len(targets))
		for i, t := range targets {
			ids[i] = t.ReviewID
		}
		return gitserver.RevertResult{}, stackErr(409, "revert_conflict",
			fmt.Sprintf("reverting %s conflicts with later changes on %s; run gs revert %s in a checkout to resolve it",
				conflict, req.BaseBranch, strings.Join(ids, " ")),
			map[string]any{"review_id": conflict})
	}

	top := commits[len(commits)-1]
	if err := refs.UpdateRef(ctx, bare, "refs/heads/"+req.Branch, top, ""); err != nil {
		return gitserver.RevertResult{}, internalErr("revert", fmt.Errorf("create branch: %w", err))
	}
	res := gitserver.RevertResult{
		Branch: req.Branch,
		Move:   gitserver.BranchMove{Branch: req.Branch, New: top},
	}
	rows := make([]manifest.ManifestRow, 0, len(commits))
	parent := baseTip
	for i, sha := range commits {
		id, err := createRevertReview(ctx, bare, h, req, i+1, revertplan.ReviewTitle(targets[i].Title), parent, sha)
		if err != nil {
			return gitserver.RevertResult{}, internalErr("revert", err)
		}
		res.ReviewIDs = append(res.ReviewIDs, id)
		rows = append(rows, manifest.ManifestRow{ReviewID: id, TipSHA: sha})
		parent = sha
	}
	body, err := manifest.MarshalBlob(&manifest.Manifest{Branch: req.Branch, BranchTip: top, Reviews: rows})
	if err != nil {
		return gitserver.RevertResult{}, internalErr("revert", err)
	}
	blob, err := refs.HashObject(ctx, bare, body)
	if err != nil {
		return gitserver.RevertResult{}, internalErr("revert", err)
	}
	if err := socket.ForceRewriteManifestRef(ctx, h, bare, req.Branch, blob); err != nil {
		return gitserver.RevertResult{}, internalErr("revert", fmt.Errorf("write manifest: %w", err))
	}
	if authoredAs != "" {
		written := make([]gitserver.ServerCommit, len(commits))
		for i, sha := range commits {
			written[i] = gitserver.ServerCommit{SHA: sha, UserULID: authoredAs}
		}
		st.publishServerCommits(ctx, req.Repo, written)
	}
	st.publishMoves(ctx, h, req.Repo, gitserver.CauseRevert, req.ActorULID, []gitserver.BranchMove{res.Move})
	return res, nil
}

// rebaseBases fills in the base of each rebase-land target that does not
// carry one, from its record (landing.RebaseBase). A base that cannot be
// told stays empty, for Validate to refuse.
func rebaseBases(ctx context.Context, bare string, h *store.Handle, targets []revertplan.Target) ([]revertplan.Target, error) {
	out := append([]revertplan.Target(nil), targets...)
	for i, t := range out {
		if !t.IsRange() || t.LandedBaseSHA != "" {
			continue
		}
		rev, _, err := h.LoadReview(ctx, t.ReviewID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		base, err := landing.RebaseBase(ctx, bare, rev)
		switch {
		case errors.Is(err, revertplan.ErrBaseUnknown):
		case err != nil:
			return nil, err
		default:
			out[i].LandedBaseSHA = base
		}
	}
	return out, nil
}

// revertCommits reverts each target's landed commit, in order, on top of
// baseTip in a scratch worktree, and returns the revert commits. A merge
// land reverts against its first parent, and a rebase land's range comes
// off as one commit (rangeRevertCommit). conflict names the target whose
// revert stopped on a conflict; nothing is kept then.
func revertCommits(ctx context.Context, bare, baseTip string, targets []revertplan.Target, opts gitcmd.CommitOptions) (commits []string, conflict string, err error) {
	tmpDir, err := os.MkdirTemp("", "gs-revert-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Remove(tmpDir); err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}
	if out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "worktree", "add", "--detach", tmpDir, baseTip).CombinedOutput(); err != nil {
		return nil, "", fmt.Errorf("worktree add: %w\n%s", err, out)
	}
	defer func() {
		// Cleanup must not be tied to a cancelled ctx.
		_ = gitcmd.Command(context.Background(), gitcmd.Options{GitDir: bare}, "worktree", "remove", "--force", tmpDir).Run()
	}()
	identity := opts.Identity.WithFallback(landCommitIdentity)
	env := []string{
		"GIT_AUTHOR_NAME=" + identity.AuthorName, "GIT_AUTHOR_EMAIL=" + identity.AuthorEmail,
		"GIT_COMMITTER_NAME=" + identity.CommitterName, "GIT_COMMITTER_EMAIL=" + identity.CommitterEmail,
		"GIT_EDITOR=true",
		// gitNothingToCommit is git's English text. BaseEnv already drops
		// every LANG and LC_* variable, which leaves git in the C locale;
		// pinning it here keeps the match from depending on that.
		"LC_ALL=C",
	}
	in := gitcmd.Options{Dir: tmpDir, Env: env, Config: gitcmd.WithSigningConfig(nil, opts.Signing)}
	for _, t := range targets {
		args := []string{"revert", "--no-edit"}
		if t.MergeKind == store.MergeKindMerge {
			args = append(args, "-m", "1")
		}
		reverted := t.LandedSHA
		if t.IsRange() {
			if reverted, err = rangeRevertCommit(ctx, in, t); err != nil {
				return nil, "", err
			}
		}
		args = append(args, reverted)
		if out, err := gitcmd.Command(ctx, in, args...).CombinedOutput(); err != nil {
			unmerged, _ := gitcmd.Command(ctx, in, "diff", "--name-only", "--diff-filter=U").Output()
			dirty, _ := gitcmd.Command(ctx, in, "status", "--porcelain").Output()
			_ = gitcmd.Command(context.Background(), in, "revert", "--abort").Run()
			if strings.TrimSpace(string(unmerged)) != "" {
				return nil, t.ReviewID, nil
			}
			// A revert that changes nothing: the commit's changes are
			// already undone (reverted by hand, or fixed the same way).
			// Only git's own word for it counts, from a run nobody killed:
			// a timeout, a missing object or a lock leaves a clean
			// worktree too.
			if ctx.Err() == nil && strings.TrimSpace(string(dirty)) == "" && strings.Contains(string(out), gitNothingToCommit) {
				return nil, "", &emptyRevertErr{reviewID: t.ReviewID}
			}
			return nil, "", fmt.Errorf("git revert %s: %w\n%s", t.ReviewID, err, out)
		}
		if t.IsRange() {
			if out, err := gitcmd.Command(ctx, in, "commit", "--amend", "--quiet", "--no-verify", "-m", revertplan.RangeMessage(t)).CombinedOutput(); err != nil {
				return nil, "", fmt.Errorf("word the revert of %s: %w\n%s", t.ReviewID, err, out)
			}
		}
		head, err := gitcmd.Command(ctx, in, "rev-parse", "HEAD").Output()
		if err != nil {
			return nil, "", fmt.Errorf("rev-parse HEAD: %w", err)
		}
		commits = append(commits, strings.TrimSpace(string(head)))
	}
	return commits, "", nil
}

// rangeRevertCommit is a commit that stands for a rebase land's whole
// range: the landed top's tree on the range's base, as if the land had
// been a squash. Reverting it undoes base..top in one commit, with the
// same conflicts and the same empty case as a squash land's revert. It is
// never referenced, so it goes with the next gc.
func rangeRevertCommit(ctx context.Context, in gitcmd.Options, t revertplan.Target) (string, error) {
	out, err := gitcmd.Command(ctx, in, "commit-tree", "--no-gpg-sign", "-p", t.LandedBaseSHA, "-m", t.Title,
		t.LandedSHA+"^{tree}").Output()
	if err != nil {
		return "", fmt.Errorf("commit-tree for %s: %w", t.ReviewID, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// gitNothingToCommit is what git revert prints when the revert would
// change nothing (pinned by TestRevertCommitsEmptyRevert).
const gitNothingToCommit = "nothing to commit"

// emptyRevertErr is a target whose revert would change nothing.
type emptyRevertErr struct{ reviewID string }

func (e *emptyRevertErr) Error() string { return e.reviewID + ": revert is empty" }

// createRevertReview records one revert review: position pos on the revert
// branch, authored by the actor, one patchset over the commit tip on base.
func createRevertReview(ctx context.Context, bare string, h *store.Handle, req gitserver.RevertRequest, pos int, title, base, tip string) (string, error) {
	num, err := store.AllocateReviewID(ctx, h)
	if err != nil {
		return "", fmt.Errorf("allocate review id: %w", err)
	}
	reviewID := fmt.Sprintf("R%d", num)
	ps, err := buildProposalPatchset(ctx, bare, h, reviewID, 1, store.PatchsetKindInitial, tip, base, "", req.ActorULID)
	if err != nil {
		return "", err
	}
	rev := &store.Review{
		ReviewID:         reviewID,
		Repo:             req.Repo.String(),
		BranchName:       req.Branch,
		BaseBranch:       req.BaseBranch,
		PositionInStack:  pos,
		AuthorULID:       req.ActorULID,
		Title:            ops.ClampTitle(title),
		Status:           store.StatusOpen,
		CreatedAt:        time.Now().UTC().Format(time.RFC3339),
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets:        []store.Patchset{ps},
	}
	if _, err := store.SaveReview(ctx, h, rev, ""); err != nil {
		return "", fmt.Errorf("save review: %w", err)
	}
	if err := store.WritePatchsetPin(ctx, bare, reviewID, 1, tip); err != nil {
		return "", fmt.Errorf("write patchset pin: %w", err)
	}
	return reviewID, nil
}

// historyRank maps every commit reachable from tip to its index in
// topological, newest-first order, for revertplan.Order.
func historyRank(ctx context.Context, bare, tip string) (map[string]int, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "rev-list", "--topo-order", tip).Output()
	if err != nil {
		return nil, fmt.Errorf("rev-list %s: %w", tip, err)
	}
	rank := map[string]int{}
	for i, line := range strings.Fields(string(out)) {
		rank[line] = i
	}
	return rank, nil
}

// validBranchName reports whether name is a branch name git accepts.
func validBranchName(ctx context.Context, name string) bool {
	return gitcmd.Command(ctx, gitcmd.Options{}, "check-ref-format", "--branch", name).Run() == nil
}
