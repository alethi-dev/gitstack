package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// ReviewDiffBase implements gitserver.Diffs.
func (s *Server) ReviewDiffBase(ctx context.Context, req gitserver.ReviewDiffBaseRequest) (gitserver.ReviewDiffTarget, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReviewDiffBase")
	defer endSpan()
	return readBare(ctx, s, req.Repo, func(bare string) (gitserver.ReviewDiffTarget, error) {
		rev := req.Review
		if rev == nil {
			var err error
			if rev, err = loadDiffReview(ctx, req.Repo, bare, req.ReviewID); err != nil {
				return gitserver.ReviewDiffTarget{}, err
			}
		}
		ps, ok := diffPatchset(rev.Patchsets, req.Patchset)
		if !ok {
			return gitserver.ReviewDiffTarget{}, gitserver.ErrPatchsetNotFound
		}
		options, err := diffBaseOptions(ctx, bare, req.ReviewID, rev, ps)
		if err != nil {
			return gitserver.ReviewDiffTarget{}, err
		}
		selected, options, err := selectDiffBase(options, req.Base)
		if err != nil {
			return gitserver.ReviewDiffTarget{}, err
		}
		if compensatePatchsetBase(ctx, bare, rev, ps, &selected) {
			// The replay wrote tree objects into the repo.
			s.touchSize(req.Repo, bare)
		}
		return gitserver.ReviewDiffTarget{
			BaseSHA:     selected.BaseSHA,
			BaseTreeSHA: selected.BaseTreeSHA,
			TipSHA:      ps.TipSHA,
			TipTreeSHA:  ps.TipTreeSHA,
			BaseBranch:  rev.BaseBranch,
			Selected:    selected,
			Options:     options,
		}, nil
	})
}

// loadDiffReview reads the review record and its branch's manifest, for a
// caller that holds neither.
func loadDiffReview(ctx context.Context, repo gitserver.RepoID, bare, reviewID string) (*gitserver.DiffReview, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	rec, _, err := h.LoadReview(ctx, reviewID)
	h.Close()
	if errors.Is(err, store.ErrNotFound) {
		return nil, gitserver.ErrReviewNotFound
	}
	if err != nil {
		return nil, err
	}
	m, err := liveBranchManifest(ctx, bare, rec.BranchName)
	if err != nil {
		return nil, err
	}
	return &gitserver.DiffReview{
		BranchName:      rec.BranchName,
		BaseBranch:      rec.BaseBranch,
		Origin:          rec.Origin,
		PositionInStack: rec.PositionInStack,
		LandedBaseSHA:   rec.LandedBaseSHA,
		Patchsets:       rec.Patchsets,
		Manifest:        m,
	}, nil
}

// liveBranchManifest reads branch's manifest. A pure branch delete
// (post-land cleanup) leaves the manifest ref behind for the next push to
// overwrite; it is treated as absent once the branch head is gone,
// matching aggregate.loadBranchManifest, so the review page and the
// per-file diff endpoint agree on the compare-base options (or the page
// selects a base the endpoint then rejects).
func liveBranchManifest(ctx context.Context, bare, branch string) (*manifest.Manifest, error) {
	if branch == "" {
		return nil, nil
	}
	if _, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch)); err != nil || !found {
		return nil, err
	}
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, nil
	}
	blob, found, err := revParseVerify(ctx, bare, ref)
	if err != nil || !found {
		return nil, err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		return nil, err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func diffPatchset(patchsets []store.Patchset, num int) (store.Patchset, bool) {
	for _, ps := range patchsets {
		if ps.Num == num {
			return ps, true
		}
	}
	return store.Patchset{}, false
}

// diffBaseOptions lists the bases a patchset can be viewed against: the
// base branch, then the parent review's tip (the default mid-stack) or the
// recorded base, then each earlier patchset's tip.
func diffBaseOptions(ctx context.Context, bare, reviewID string, rev *gitserver.DiffReview, ps store.Patchset) ([]gitserver.DiffBase, error) {
	parent, hasParent := parentReview(rev.Manifest, reviewID)
	isBottom := !hasParent && rev.PositionInStack <= 1

	var options []gitserver.DiffBase
	if branch, err := branchDiffBase(ctx, bare, rev, ps, isBottom); err == nil {
		options = append(options, branch)
	} else if isBottom {
		return nil, err
	}

	defaultKey := "branch"
	if hasParent {
		base, err := diffBaseFromCommit(ctx, bare, "parent", parent.ReviewID, "parent review", parent.TipSHA)
		if err != nil {
			return nil, err
		}
		options = append(options, base)
		defaultKey = "parent"
	} else if !isBottom && ps.BaseSHA != "" {
		base, err := diffBaseFromCommit(ctx, bare, "recorded", "recorded base", shortSHA(ps.BaseSHA), ps.BaseSHA)
		if err != nil {
			return nil, err
		}
		options = append(options, base)
		defaultKey = "recorded"
	}

	for _, prior := range rev.Patchsets {
		if prior.Num >= ps.Num {
			continue
		}
		tree := prior.TipTreeSHA
		if tree == "" {
			var err error
			if tree, err = commitTreeSHA(ctx, bare, prior.TipSHA); err != nil {
				return nil, err
			}
		}
		options = append(options, gitserver.DiffBase{
			Key:         fmt.Sprintf("patchset:%d", prior.Num),
			Label:       fmt.Sprintf("patch %d", prior.Num),
			Detail:      "same review",
			BaseSHA:     prior.TipSHA,
			BaseTreeSHA: tree,
		})
	}

	if len(options) == 0 {
		return nil, errors.New("review diff base: no compare bases")
	}
	for i := range options {
		options[i].IsDefault = options[i].Key == defaultKey
	}
	return options, nil
}

func branchDiffBase(ctx context.Context, bare string, rev *gitserver.DiffReview, ps store.Patchset, isBottom bool) (gitserver.DiffBase, error) {
	label := rev.BaseBranch
	if label == "" {
		label = "base branch"
	}
	// A bottom review's base branch is where the patchset itself starts
	// (patchsetOwnBase), the base gs review diff and the review patch API
	// show. For a PR-synced review that is the PR's three-dot base: once
	// the base branch advances past the PR's branch point, a two-dot diff
	// against the moved tip drifts and, when the base also touched the
	// PR's files, collapses to an empty delta. Higher up the stack it is
	// where the review's tip forked from the base branch.
	var base string
	var err error
	if isBottom {
		base, err = patchsetOwnBase(ctx, bare, rev.Origin, rev.BaseBranch, rev.LandedBaseSHA, ps)
	} else {
		base, err = resolveBase(ctx, bare, "", ps.TipSHA, rev.BaseBranch)
	}
	if err != nil {
		return gitserver.DiffBase{}, err
	}
	return diffBaseFromCommit(ctx, bare, "branch", label, "base branch", base)
}

func diffBaseFromCommit(ctx context.Context, bare, key, label, detail, sha string) (gitserver.DiffBase, error) {
	tree, err := commitTreeSHA(ctx, bare, sha)
	if err != nil {
		return gitserver.DiffBase{}, err
	}
	return gitserver.DiffBase{Key: key, Label: label, Detail: detail, BaseSHA: sha, BaseTreeSHA: tree}, nil
}

func selectDiffBase(options []gitserver.DiffBase, requested string) (gitserver.DiffBase, []gitserver.DiffBase, error) {
	requested = strings.TrimSpace(requested)
	for i := range options {
		if requested == "" {
			if !options[i].IsDefault {
				continue
			}
		} else if options[i].Key != requested {
			continue
		}
		options[i].IsSelected = true
		return options[i], options, nil
	}
	if requested == "" && len(options) > 0 {
		options[0].IsSelected = true
		return options[0], options, nil
	}
	// A page opened against the parent review keeps asking for it after the
	// branch is deleted (a land that deleted it, gs cleanup), which retires
	// the manifest the parent option comes from. The recorded base is the
	// parent's tip as this patchset was pushed, so it stands in.
	if requested == "parent" {
		for i := range options {
			if options[i].Key == "recorded" {
				options[i].IsSelected = true
				return options[i], options, nil
			}
		}
	}
	return gitserver.DiffBase{}, options, gitserver.ErrUnknownDiffBase
}

func parentReview(m *manifest.Manifest, reviewID string) (manifest.ManifestRow, bool) {
	if m == nil {
		return manifest.ManifestRow{}, false
	}
	for i, row := range m.Reviews {
		if row.ReviewID == reviewID && i > 0 {
			return m.Reviews[i-1], true
		}
	}
	return manifest.ManifestRow{}, false
}

func shortSHA(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}

// compensatePatchsetBase fixes up a selected "patchset:N" compare base for
// base drift. The two patchset tips sit on different bases whenever the
// stack below moved between the pushes (a lower review revised/extended,
// or the branch rebased), so a naive diff of the tips renders that drift
// (the lower reviews' changes) instead of this review's own evolution
// (issue #107). When the bases differ, replay the prior patchset's own
// delta onto the current patchset's base and diff against the resulting
// tree instead. On any failure (e.g. the drift overlaps the prior
// patchset's changes) the naive prior-tip base is kept. Only the selected
// option is compensated: the other options' SHAs are never rendered or
// diffed. replayed reports that a replay ran (rather than hitting the
// cache), which writes objects into the repo.
func compensatePatchsetBase(ctx context.Context, bare string, rev *gitserver.DiffReview, current store.Patchset, selected *gitserver.DiffBase) (replayed bool) {
	if !strings.HasPrefix(selected.Key, "patchset:") {
		return false
	}
	priorNum, err := strconv.Atoi(strings.TrimPrefix(selected.Key, "patchset:"))
	if err != nil {
		return false
	}
	prior, ok := diffPatchset(rev.Patchsets, priorNum)
	if !ok {
		return false
	}
	priorBase, err := resolveBase(ctx, bare, prior.BaseSHA, prior.TipSHA, rev.BaseBranch)
	if err != nil {
		return false
	}
	currentBase, err := resolveBase(ctx, bare, current.BaseSHA, current.TipSHA, rev.BaseBranch)
	if err != nil {
		return false
	}
	if priorBase == "" || currentBase == "" || priorBase == currentBase {
		return false
	}
	tree, ok, replayed := cachedReplayTree(ctx, bare, priorBase, currentBase, prior.TipSHA)
	if !ok {
		return replayed
	}
	selected.BaseSHA = tree
	selected.BaseTreeSHA = tree
	return replayed
}

// cachedReplayTree memoizes replayTree per (bare, priorBase, currentBase,
// priorTip). All inputs are immutable ids, so entries (including failures)
// never go stale. replayed is false on a cache hit.
//
// The replayed tree is loose objects in the folder it was replayed in: a
// cache, which can be evicted and filled again from the truth without
// them, so a hit checks the tree is still in the folder and replays again
// when it is not.
func cachedReplayTree(ctx context.Context, bare, priorBase, currentBase, priorTip string) (tree string, ok, replayed bool) {
	key := bare + "\x00" + priorBase + "\x00" + currentBase + "\x00" + priorTip
	if tree, ok := replayTreeCache.get(key); ok {
		if tree == "" || gitCommand(ctx, bare, "cat-file", "-e", tree+"^{tree}").Run() == nil {
			return tree, tree != "", false
		}
	}
	tree, ok = replayTree(ctx, bare, priorBase, currentBase, priorTip)
	if !ok {
		tree = ""
	}
	replayTreeCache.put(key, tree)
	return tree, ok, true
}

// replayPatchMaxBytes caps the raw patch buffered for a replay. It is far
// above a per-file diff's cap because this patch is the review's whole
// delta; beyond it compensation is skipped and the naive compare kept.
const replayPatchMaxBytes = 8 * 1024 * 1024

// replayTree replays the prior patchset's own delta (priorBase→priorTip)
// onto currentBase in a temporary index and returns the resulting tree id:
// the prior patchset's content as it would look rebased onto the current
// patchset's base. `git apply --3way` does a per-file three-way merge (the
// --full-index patch carries the blob ids it needs) and exits non-zero on
// conflicts, so ok=false means the drift genuinely overlaps the prior
// patchset's changes. This is the one read that writes: loose objects
// (merged blobs, the result tree) into the bare repo, never a ref. They
// are unreferenced, deterministic and gc-prunable, so it takes no repo
// lock.
func replayTree(ctx context.Context, bare, priorBase, currentBase, priorTip string) (string, bool) {
	var patch bytes.Buffer
	truncated, err := streamLimited(gitCommand(ctx, bare,
		"diff", "--no-ext-diff", "--no-textconv", "--full-index", "--binary", priorBase, priorTip), replayPatchMaxBytes, &patch)
	if err != nil || truncated {
		return "", false
	}
	idx, err := os.CreateTemp("", "gitstack-replay-index-*")
	if err != nil {
		return "", false
	}
	idxPath := idx.Name()
	_ = idx.Close()
	defer func() { _ = os.Remove(idxPath) }()
	// A conflicting `apply --3way` spills conflict-marker files into the
	// process cwd even with --cached (git-apply's spill is cwd-relative and
	// ignores GIT_WORK_TREE). Run the replay commands from a scratch dir so
	// nothing can leak into the server's cwd; --git-dir must be absolute
	// for that.
	scratch, err := os.MkdirTemp("", "gitstack-replay-worktree-*")
	if err != nil {
		return "", false
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	absBare, err := filepath.Abs(bare)
	if err != nil {
		return "", false
	}
	// GIT_INDEX_FILE is the only operation-specific variable; it is layered
	// on the runner's sanitized base env, which already drops any ambient
	// GIT_INDEX_FILE.
	extraEnv := []string{"GIT_INDEX_FILE=" + idxPath}

	if _, err := gitBytesEnvDir(ctx, absBare, scratch, extraEnv, nil, "read-tree", currentBase); err != nil {
		return "", false
	}
	if len(bytes.TrimSpace(patch.Bytes())) > 0 {
		if _, err := gitBytesEnvDir(ctx, absBare, scratch, extraEnv, patch.Bytes(), "apply", "--cached", "--3way"); err != nil {
			return "", false
		}
	}
	out, err := gitBytesEnvDir(ctx, absBare, scratch, extraEnv, nil, "write-tree")
	if err != nil {
		return "", false
	}
	tree := strings.TrimSpace(string(out))
	if tree == "" {
		return "", false
	}
	return tree, true
}

// gitBytesEnvDir runs git in dir with extraEnv layered on the runner's
// environment and stdin fed from stdin (when not nil).
func gitBytesEnvDir(ctx context.Context, bare, dir string, extraEnv []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Dir: dir, Env: extraEnv}, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
