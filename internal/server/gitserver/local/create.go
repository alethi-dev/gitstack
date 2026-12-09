package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// CreateReview implements gitserver.Stacks for the web forms: with
// CompareTo set, a native, landable review over the commits Branch has and
// CompareTo lacks, on its own one-row manifest; with CompareTo "", a review
// over the commits above the top of Branch's stack, appended to its
// manifest. Either way the review id comes from the allocator, the record
// and pin are written first and deleted again if the manifest CAS loses,
// and the whole create holds the repo lock.
func (st *Stacks) CreateReview(ctx context.Context, req gitserver.CreateReviewRequest) (_ gitserver.StackChange, err error) {
	if e := st.authorizeStack(ctx, req.Repo, req.AuthorULID, strings.TrimSpace(req.Branch)); e != nil {
		return gitserver.StackChange{}, e
	}
	if e := textErr(map[string]string{"title": req.Title, "description": req.Description}); e != nil {
		return gitserver.StackChange{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	repoQual := req.Repo.String()
	authorULID := refs.SystemULID
	if req.AuthorULID != "" {
		authorULID = req.AuthorULID
	}

	defer st.srv.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.StackChange{}, internalErr("review_store", err)
	}
	defer h.Close()
	// The branch's stack, and the base a compare names (whose records the
	// create checks for a stack of its own), as their manifests say.
	base := strings.TrimSpace(req.CompareTo)
	if base == req.DefaultBranch {
		base = ""
	}
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, req.DefaultBranch, strings.TrimSpace(req.Branch), base); err != nil {
		return gitserver.StackChange{}, catchUpStackErr(err)
	}
	var rec *store.Review
	var version string
	if req.CompareTo != "" {
		rec, version, err = createBranchDeltaReview(ctx, bare, h, repoQual, req.DefaultBranch, req.CompareTo, req.Branch, req.Title, authorULID)
	} else {
		rec, version, err = promoteUncoveredToReview(ctx, bare, h, repoQual, req.Branch, req.Title, authorULID)
	}
	if err != nil {
		return gitserver.StackChange{}, createErr(err)
	}
	if req.Description != "" {
		// The review exists either way; a failed description save is not
		// worth failing the create over, and the review page can set it.
		if err := store.SetBranchDescriptionIfUnset(ctx, h, req.Branch, req.Description, req.AuthorULID); err != nil {
			log.ErrorContext(ctx, "create review: set stack description", "branch", req.Branch, "err", err)
		}
	}
	return gitserver.StackChange{
		Branch:  req.Branch,
		Reviews: []gitserver.ReviewRecord{{Review: *rec, Version: version}},
	}, nil
}

var (
	errSameBranch         = errors.New("base and compare branches must differ")
	errBranchNotFound     = errors.New("branch not found")
	errNoDeltaCommits     = errors.New("no commits between branches")
	errCompareHasReviews  = errors.New("compare branch already has reviews")
	errNoUncoveredCommits = errors.New("no uncovered commits")
)

// mergeInSliceError refuses a create whose commits hold a merge commit
// (Merge, the newest one; landing.SliceMerge), as the push refuses one.
type mergeInSliceError struct {
	Merge string
}

func (e *mergeInSliceError) Error() string {
	return "the review's commits hold merge commit " + e.Merge
}

// createErr maps a create failure to its refusal. A refused base carries
// the store.BaseError code in details, so the web form can word it.
func createErr(err error) *gitserver.StackError {
	var be *store.BaseError
	var me *mergeInSliceError
	switch {
	case errors.Is(err, errSameBranch):
		return stackErr(400, "same_branch", "pick two different branches", nil)
	case errors.Is(err, errBranchNotFound):
		return stackErr(404, "branch_not_found", "branch not found", nil)
	case errors.Is(err, errCompareHasReviews):
		return stackErr(409, "compare_has_reviews", "compare branch already has reviews; use its stack", nil)
	case errors.As(err, &be):
		return stackErr(409, "bad_base", be.Msg, map[string]any{"base_code": be.Code})
	case errors.As(err, &me):
		return stackErr(409, "merge_in_review", "the review's commits contain merge commit "+shortSHA(me.Merge)+
			": a review's commits must be a straight line, because landing replays them one by one and would carry in commits "+
			"the merge brought that the review's diff never showed. Rebuild the branch without merges", map[string]any{"merge_sha": me.Merge})
	case errors.Is(err, errNoDeltaCommits):
		return stackErr(409, "no_delta_commits", "no commits between the selected branches", nil)
	case errors.Is(err, errNoUncoveredCommits):
		return stackErr(409, "no_uncovered_commits", "branch has no uncovered commits", nil)
	case errors.Is(err, store.ErrNotFound):
		return stackErr(409, "top_review_not_found", "top review not found", nil)
	case errors.Is(err, socket.ErrManifestContention):
		return stackErr(409, "manifest_contention", "the branch's reviews changed concurrently; retry in a moment", nil)
	}
	return internalErr("create_review", err)
}

// branchTipSHA resolves refs/heads/<branch> to a commit SHA, returning
// errBranchNotFound when the ref does not exist. The name is form-supplied:
// an option-shaped value (leading dash) is refused before git sees it, and
// the lookup is prefixed and placed after --end-of-options so the value can
// only ever be read as a ref.
func branchTipSHA(ctx context.Context, bare, branch string) (string, error) {
	if strings.HasPrefix(branch, "-") || !gitserver.ValidRefName(refs.StackTipRef(branch)) {
		return "", errBranchNotFound
	}
	out, err := gitBytes(ctx, bare, "rev-parse", "--verify", "--quiet", "--end-of-options", refs.StackTipRef(branch)+"^{commit}")
	if err != nil {
		return "", errBranchNotFound
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", errBranchNotFound
	}
	return sha, nil
}

// createBranchDeltaReview materializes a native, landable review covering
// the commits in compare-but-not-base. The review lives on the compare
// branch with its own one-row manifest, which names base as the stack's
// base when it is not the repo default, exactly as gs review create --base
// would. It refuses when the compare branch already carries open reviews
// (its own stack) or the base does (another stack's branch). The pair is
// checked here, under the lock; the web form's preview checks it unlocked,
// so its verdict is advisory until this re-checks.
func createBranchDeltaReview(ctx context.Context, bare string, h *store.Handle, repoQual, defaultBranch, base, compare, title, authorULID string) (*store.Review, string, error) {
	base = strings.TrimSpace(base)
	compare = strings.TrimSpace(compare)
	pair, err := resolveBranchDeltaPair(ctx, h, bare, repoQual, defaultBranch, base, compare)
	if err != nil {
		return nil, "", err
	}
	tipSHA, mergeBase, commitSHAs, oldBlob := pair.tipSHA, pair.mergeBase, pair.commitSHAs, pair.manifestBlob
	tipTree, err := commitTreeSHA(ctx, bare, tipSHA)
	if err != nil {
		return nil, "", err
	}
	baseTree, err := commitTreeSHA(ctx, bare, mergeBase)
	if err != nil {
		return nil, "", err
	}
	reviewID, err := allocateUnusedReviewID(ctx, h)
	if err != nil {
		return nil, "", err
	}
	if title == "" {
		title = compare + " → " + base
		if subj, err := gitBytes(ctx, bare, "show", "-s", "--format=%s", tipSHA); err == nil {
			if s := strings.TrimSpace(string(subj)); s != "" {
				title = s
			}
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec := &store.Review{
		ReviewID:         reviewID,
		Repo:             repoQual,
		BranchName:       compare,
		BaseBranch:       base,
		PositionInStack:  1,
		AuthorULID:       authorULID,
		Title:            title,
		Status:           store.StatusOpen,
		CreatedAt:        now,
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num:          1,
			Kind:         store.PatchsetKindInitial,
			TipSHA:       tipSHA,
			TipTreeSHA:   tipTree,
			BaseSHA:      mergeBase,
			BaseTreeSHA:  baseTree,
			CommitSHAs:   commitSHAs,
			BranchPushID: "web-delta-" + reviewID,
			CreatedAt:    now,
			PushedByULID: authorULID,
		}},
	}
	m := &manifest.Manifest{
		Branch:    refs.ManifestBranch(compare),
		BranchTip: tipSHA,
		Reviews:   []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: tipSHA}},
	}
	if base != defaultBranch {
		m.Base = base
	}
	version, err := saveReviewWithManifest(ctx, h, bare, rec, compare, m, oldBlob)
	if err != nil {
		return nil, "", err
	}
	return rec, version, nil
}

// promoteUncoveredToReview opens a review over the commits above the top of
// branch's stack and appends it to the manifest.
func promoteUncoveredToReview(ctx context.Context, bare string, h *store.Handle, repoQual, branch, title, authorULID string) (*store.Review, string, error) {
	seg, found, err := uncoveredTarget(ctx, bare, branch)
	if err != nil {
		return nil, "", err
	}
	if !found {
		return nil, "", errNoUncoveredCommits
	}
	manifestRef, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, "", err
	}
	oldBlob, err := refs.ReadTip(ctx, bare, manifestRef)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil, "", errNoUncoveredCommits
	}
	if err != nil {
		return nil, "", err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", oldBlob)
	if err != nil {
		return nil, "", err
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return nil, "", err
	}
	if len(m.Reviews) == 0 || m.Reviews[len(m.Reviews)-1].TipSHA != seg.baseSHA {
		return nil, "", errNoUncoveredCommits
	}
	top, _, err := h.LoadReview(ctx, seg.baseReview)
	if err != nil {
		return nil, "", err
	}
	commitBody, err := gitBytes(ctx, bare, "rev-list", "--reverse", seg.baseSHA+".."+seg.tipSHA)
	if err != nil {
		return nil, "", err
	}
	commitSHAs := nonEmptyLines(string(commitBody))
	if len(commitSHAs) == 0 {
		return nil, "", errNoUncoveredCommits
	}
	if merge, err := landing.SliceMerge(ctx, bare, seg.tipSHA, seg.baseSHA); err != nil {
		return nil, "", err
	} else if merge != "" {
		return nil, "", &mergeInSliceError{Merge: merge}
	}
	tipTree, err := commitTreeSHA(ctx, bare, seg.tipSHA)
	if err != nil {
		return nil, "", err
	}
	reviewID, err := allocateUnusedReviewID(ctx, h)
	if err != nil {
		return nil, "", err
	}
	if title == "" {
		title = seg.subject
	}
	if title == "" {
		title = "Uncovered commits"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec := &store.Review{
		ReviewID:         reviewID,
		Repo:             repoQual,
		BranchName:       branch,
		BaseBranch:       top.BaseBranch,
		PositionInStack:  len(m.Reviews) + 1,
		AuthorULID:       authorULID,
		Title:            title,
		Status:           store.StatusOpen,
		CreatedAt:        now,
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num:          1,
			Kind:         store.PatchsetKindInitial,
			TipSHA:       seg.tipSHA,
			TipTreeSHA:   tipTree,
			BaseSHA:      seg.baseSHA,
			BaseTreeSHA:  seg.baseTreeSHA,
			CommitSHAs:   commitSHAs,
			BranchPushID: "web-uncovered-" + reviewID,
			CreatedAt:    now,
			PushedByULID: authorULID,
		}},
	}
	// A new review starts from the stack's reviewer list.
	if err := store.SeedReviewers(ctx, h, rec); err != nil {
		return nil, "", err
	}
	m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: reviewID, TipSHA: seg.tipSHA})
	m.BranchTip = seg.tipSHA
	version, err := saveReviewWithManifest(ctx, h, bare, rec, branch, m, oldBlob)
	if err != nil {
		return nil, "", err
	}
	return rec, version, nil
}

// saveReviewWithManifest writes rec and its patchset pin, then CASes the
// branch manifest from oldBlob to m. When anything after the record write
// fails, the record is deleted again, so a lost manifest race leaves no
// review behind. It returns the record's version.
func saveReviewWithManifest(ctx context.Context, h *store.Handle, bare string, rec *store.Review, branch string, m *manifest.Manifest, oldBlob string) (string, error) {
	version, err := store.SaveReview(ctx, h, rec, "")
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = store.DeleteReview(context.Background(), h, bare, rec.ReviewID)
		}
	}()
	ps := rec.Patchsets[0]
	if err := store.WritePatchsetPin(ctx, bare, rec.ReviewID, ps.Num, ps.TipSHA); err != nil {
		return "", err
	}
	nextBody, err := manifest.MarshalBlob(m)
	if err != nil {
		return "", err
	}
	nextBlob, err := refs.HashObject(ctx, bare, nextBody)
	if err != nil {
		return "", err
	}
	if err := socket.RewriteManifestRef(ctx, h, bare, branch, nextBlob, oldBlob); err != nil {
		return "", err
	}
	cleanup = false
	return version, nil
}

// uncoveredSeg is the run of commits above the top of a stack.
type uncoveredSeg struct {
	baseSHA, tipSHA, subject, baseTreeSHA, baseReview string
	commits                                           int
}

// uncoveredTarget finds the commits on branch above its manifest's top
// review. found is false when the branch head or its manifest is gone, the
// manifest lists no review, or nothing sits above the top review.
func uncoveredTarget(ctx context.Context, bare, branch string) (uncoveredSeg, bool, error) {
	if branch == "" {
		return uncoveredSeg{}, false, nil
	}
	// A pure branch delete (post-land cleanup) leaves the manifest ref
	// behind for the next push to overwrite: treat it as absent once the
	// branch head is gone.
	if _, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch)); err != nil || !found {
		return uncoveredSeg{}, false, err
	}
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return uncoveredSeg{}, false, nil
	}
	blob, found, err := revParseVerify(ctx, bare, ref)
	if err != nil || !found {
		return uncoveredSeg{}, false, err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		return uncoveredSeg{}, false, err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return uncoveredSeg{}, false, err
	}
	if len(m.Reviews) == 0 {
		return uncoveredSeg{}, false, nil
	}
	baseSHA := strings.TrimSpace(m.Reviews[len(m.Reviews)-1].TipSHA)
	if baseSHA == "" {
		return uncoveredSeg{}, false, nil
	}
	tipSHA, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch))
	if err != nil || !found {
		return uncoveredSeg{}, false, err
	}
	tipSHA = strings.TrimSpace(tipSHA)
	if tipSHA == "" || tipSHA == baseSHA {
		return uncoveredSeg{}, false, nil
	}
	revs, err := gitBytes(ctx, bare, "rev-list", "--reverse", baseSHA+".."+tipSHA)
	if err != nil {
		return uncoveredSeg{}, false, err
	}
	commits := len(nonEmptyLines(string(revs)))
	if commits == 0 {
		return uncoveredSeg{}, false, nil
	}
	subj, err := gitBytes(ctx, bare, "show", "-s", "--format=%s", tipSHA)
	if err != nil {
		return uncoveredSeg{}, false, err
	}
	subject := strings.TrimSpace(string(subj))
	if subject == "" {
		subject = "(no commit message)"
	}
	baseTree, err := commitTreeSHA(ctx, bare, baseSHA)
	if err != nil {
		return uncoveredSeg{}, false, err
	}
	return uncoveredSeg{baseSHA: baseSHA, tipSHA: tipSHA, subject: subject, baseTreeSHA: baseTree,
		baseReview: m.Reviews[len(m.Reviews)-1].ReviewID, commits: commits}, true, nil
}

// allocateUnusedReviewID allocates the next review id, skipping any the
// allocator hands out that a record already uses (a repo whose allocator
// fell behind its records).
func allocateUnusedReviewID(ctx context.Context, h *store.Handle) (string, error) {
	existing, err := h.ListReviewIDs(ctx)
	if err != nil {
		return "", err
	}
	maxExisting := 0
	for _, id := range existing {
		n, ok := reviewIDNumber(id)
		if ok && n > maxExisting {
			maxExisting = n
		}
	}
	for attempt := 0; attempt < maxExisting+8; attempt++ {
		num, err := store.AllocateReviewID(ctx, h)
		if err != nil {
			return "", err
		}
		reviewID := fmt.Sprintf("R%d", num)
		if num <= maxExisting {
			continue
		}
		if _, _, err := h.LoadReview(ctx, reviewID); errors.Is(err, store.ErrNotFound) {
			return reviewID, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("review allocator did not find an unused id")
}

func reviewIDNumber(reviewID string) (int, bool) {
	if !strings.HasPrefix(reviewID, "R") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(reviewID, "R"))
	return n, err == nil
}

func commitTreeSHA(ctx context.Context, bare, sha string) (string, error) {
	if strings.TrimSpace(sha) == "" {
		return "", errors.New("commit tree: empty sha")
	}
	body, err := gitBytes(ctx, bare, "rev-parse", sha+"^{tree}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

func nonEmptyLines(s string) []string {
	raw := strings.Split(strings.TrimSpace(s), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// gitCommand is a git command against bare.
func gitCommand(ctx context.Context, bare string, args ...string) *exec.Cmd {
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...)
}
