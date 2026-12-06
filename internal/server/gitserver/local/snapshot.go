package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Snapshot implements gitserver.ReviewReads: the git half of the review
// page, read the way the review aggregate always read it. The ETag is
// computed first, so a conditional request that still matches costs only
// the review record and the ETag's ref reads.
func (s *Server) Snapshot(ctx context.Context, req gitserver.SnapshotRequest) (gitserver.ReviewSnapshot, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Snapshot")
	defer endSpan()
	return readBare(ctx, s, req.Repo, func(bare string) (gitserver.ReviewSnapshot, error) {
		h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if err != nil {
			return gitserver.ReviewSnapshot{}, fmt.Errorf("load_review: %w", err)
		}
		defer h.Close()
		rev, version, err := h.LoadReview(ctx, req.ReviewID)
		if errors.Is(err, store.ErrNotFound) {
			return gitserver.ReviewSnapshot{}, gitserver.ErrReviewNotFound
		}
		if err != nil {
			return gitserver.ReviewSnapshot{}, fmt.Errorf("load_review: %w", err)
		}
		etag, readyLine, err := reviewETag(ctx, h, bare, req.ReviewID, rev.BranchName, req.BaseBranch, version)
		if err != nil {
			return gitserver.ReviewSnapshot{}, fmt.Errorf("etag: %w", err)
		}
		snap := gitserver.ReviewSnapshot{ETag: etag, Record: gitserver.ReviewRecord{Review: *rev, Version: version}}
		viewPS, ok := viewPatchset(rev, req.Patchset)
		if !ok {
			return snap, gitserver.ErrPatchsetNotFound
		}
		if req.IfNoneMatch != "" && req.IfNoneMatch == etag {
			return snap, gitserver.ErrNotModified
		}

		var projErr, manifestErr, siblingsErr error
		var siblings []store.Record
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			snap.Projection, projErr = projection.ProjectReview(ctx, h, req.ReviewID, rev.AuthorULID)
		}()
		go func() {
			defer wg.Done()
			snap.Manifest, manifestErr = snapshotManifest(ctx, bare, rev.BranchName)
		}()
		go func() {
			defer wg.Done()
			siblings, siblingsErr = h.ListReviewRecords(ctx, store.Filter{
				Repo: rev.Repo, Branch: rev.BranchName, Status: store.StatusOpen,
			})
		}()
		wg.Wait()
		if projErr != nil {
			return snap, fmt.Errorf("project_review: %w", projErr)
		}
		if manifestErr != nil {
			return snap, fmt.Errorf("manifest: %w", manifestErr)
		}
		if siblingsErr != nil {
			return snap, fmt.Errorf("siblings: %w", siblingsErr)
		}
		snap.Siblings = reviewRecords(siblings)
		snap.ReadyThrough = snapshotReadyThrough(readyLine, snap.Manifest, siblings)
		// The other siblings' projections, from one read of their ops.
		var others []projection.ReviewAuthor
		for _, sib := range siblings {
			if sib.Review.ReviewID != req.ReviewID {
				others = append(others, projection.ReviewAuthor{ReviewID: sib.Review.ReviewID, AuthorULID: sib.Review.AuthorULID})
			}
		}
		snap.SiblingProjections, err = projection.ProjectReviews(ctx, h, others)
		if err != nil {
			return snap, fmt.Errorf("sibling_projection: %w", err)
		}

		viewTree := ""
		if viewPS != nil {
			viewTree = viewPS.TipTreeSHA
		}
		gitOps := &execGitOps{bare: bare}
		trees := newTreeCache(bare)
		// The view's default diff base, the left side old-side anchors map
		// onto: read once, and only when a comment needs it.
		var oldTree string
		oldTreeRead := false
		viewBaseTree := func() string {
			if !oldTreeRead {
				oldTreeRead = true
				oldTree = defaultBaseTree(ctx, bare, req.ReviewID, rev, snap.Manifest, viewPS)
			}
			return oldTree
		}
		snap.Display = map[string]diffmap.DisplayPosition{}
		for _, c := range snap.Projection.Comments {
			if !projection.MatchesFilter(c.ClientKind, req.Filter) {
				continue
			}
			target := viewTree
			if c.Anchor.IsOld() {
				target = viewBaseTree()
			}
			snap.Display[c.ID] = displayForComment(ctx, c.Anchor, target, gitOps, trees)
		}

		if rev.Status == store.StatusLanded && rev.LandedMergeKind == store.MergeKindRebase {
			base, err := landing.RebaseBase(ctx, bare, rev)
			if err != nil && !errors.Is(err, revertplan.ErrBaseUnknown) {
				log.Warn("review snapshot: rebase land's base unknown", "review", rev.ReviewID, "err", err)
			}
			snap.LandedBase = base
		}

		// The latest patchset's own diff, sized. Its resolved base also
		// stands in for a bottom review's empty one in the policy checks
		// below, so they run no merge-base of their own and are memoized
		// by base and tip.
		policyRev := rev
		if latest, ok := pickPatchset(rev.Patchsets, 0); ok {
			base, err := patchsetOwnBase(ctx, bare, rev.Origin, rev.BaseBranch, rev.LandedBaseSHA, latest)
			if err == nil {
				var st gitserver.DiffStat
				if st, err = cachedDiffStat(ctx, bare, base, latest.TipSHA); err == nil {
					snap.Stat = &st
				}
				if latest.BaseSHA == "" {
					resolved := *rev
					resolved.Patchsets = slices.Clone(rev.Patchsets)
					resolved.Patchsets[len(resolved.Patchsets)-1].BaseSHA = base
					policyRev = &resolved
				}
			}
			if err != nil {
				log.Warn("review snapshot: latest patchset's diff size unknown", "review", rev.ReviewID, "err", err)
			}
		}

		if req.BaseBranch != "" {
			snap.Config, snap.ConfigErr = readConfig(ctx, bare, req.BaseBranch)
			snap.TouchesConfig = map[string]bool{}
			for _, r := range append([]*store.Review{policyRev}, recordReviews(siblings)...) {
				if _, done := snap.TouchesConfig[r.ReviewID]; done || (r != policyRev && r.Status != store.StatusOpen) {
					continue
				}
				touches, err := reviewpolicy.ReviewTouchesOwnersFile(ctx, bare, r)
				if err != nil {
					log.Warn("review capabilities: policy-file check failed; assuming it touches one",
						"review", r.ReviewID, "err", err)
					touches = true
				}
				snap.TouchesConfig[r.ReviewID] = touches
			}
			if snap.ConfigErr == nil && reviewpolicy.NeedsChangedFiles(snap.Config[reviewpolicy.PolicyPath]) {
				snap.ChangedFiles = changedFilesOf(ctx, bare, snap.TouchesConfig, append([]*store.Review{policyRev}, recordReviews(siblings)...))
			}
			if snap.ConfigErr == nil {
				snap.PolicyChanges, _ = policyChangesOf(ctx, bare, snap.Config[policyscript.Path] != nil, snap.TouchesConfig,
					append([]*store.Review{policyRev}, recordReviews(siblings)...), newBaseTips(bare).tip)
			}
		}
		return snap, nil
	})
}

// changedFilesOf lists the changed files of each review in want, for the
// landing policy's path rules. A review whose files can't be listed is
// left out, which the approval policy reads as unknown (the strictest
// rule); ok is false then.
func changedFilesOfReviews(ctx context.Context, bare string, revs []*store.Review, want func(*store.Review) bool) (map[string][]string, bool) {
	out := map[string][]string{}
	ok := true
	for _, r := range revs {
		if _, done := out[r.ReviewID]; done || !want(r) {
			continue
		}
		files, err := reviewpolicy.ReviewChangedFiles(ctx, bare, r)
		if err != nil {
			log.Warn("review approvals: changed files unknown; holding it to the strictest path rule",
				"review", r.ReviewID, "err", err)
			ok = false
			continue
		}
		out[r.ReviewID] = files
	}
	return out, ok
}

// changedFilesOf is changedFilesOfReviews for the reviews the snapshot
// checked for policy-file edits.
func changedFilesOf(ctx context.Context, bare string, checked map[string]bool, revs []*store.Review) map[string][]string {
	out, _ := changedFilesOfReviews(ctx, bare, revs, func(r *store.Review) bool {
		_, ok := checked[r.ReviewID]
		return ok
	})
	return out
}

// policyChangesOf reads what each review in revs that checked holds (the
// reviews checked for policy-file edits) changes for policy.star: all of
// them when the base has a script, else only those that change
// policy.star itself, which run their own version. Without a script a
// review that changes an owner-controlled file (checked true) is asked
// first whether policy.star is among them (one diff, memoized per
// patchset), and one that changes only the others gets the zero change,
// TouchesScript false, with no facts read. Memoized per patchset and
// base branch tip (baseTip, read in process) in reviewpolicy. Each change
// is carried without its Diffs (gitserver.PolicyChange.WithoutDiffs). A
// review whose change can't be read is left out, which the approval
// policy reads as policy_unavailable; ok is false then. nil when nothing
// needs reading.
func policyChangesOf(ctx context.Context, bare string, script bool, checked map[string]bool, revs []*store.Review,
	baseTip func(branch string) string) (map[string]gitserver.PolicyChange, bool) {
	var out map[string]gitserver.PolicyChange
	ok := true
	for _, r := range revs {
		touches, isChecked := checked[r.ReviewID]
		if !isChecked || (!script && !touches) {
			continue
		}
		if _, done := out[r.ReviewID]; done {
			continue
		}
		if !script {
			if t, err := reviewpolicy.ReviewTouchesPath(ctx, bare, r, policyscript.Path); err == nil && !t {
				if out == nil {
					out = map[string]gitserver.PolicyChange{}
				}
				out[r.ReviewID] = gitserver.PolicyChange{}
				continue
			}
		}
		pc, err := policyChange(ctx, bare, r, baseTip(r.BaseBranch))
		if err != nil {
			log.Warn("review approvals: policy.star change unknown", "review", r.ReviewID, "err", err)
			ok = false
			continue
		}
		if out == nil {
			out = map[string]gitserver.PolicyChange{}
		}
		out[r.ReviewID] = pc.WithoutDiffs()
	}
	return out, ok
}

func recordReviews(recs []store.Record) []*store.Review {
	out := make([]*store.Review, len(recs))
	for i, r := range recs {
		out[i] = r.Review
	}
	return out
}

// viewPatchset is the patchset numbered num, or the latest for 0 (nil when
// the review has none yet). ok is false when no patchset has that number.
func viewPatchset(rev *store.Review, num int) (*store.Patchset, bool) {
	for i := len(rev.Patchsets) - 1; i >= 0; i-- {
		if num == 0 || rev.Patchsets[i].Num == num {
			ps := rev.Patchsets[i]
			return &ps, true
		}
	}
	return nil, num == 0
}

// snapshotManifest reads the branch's manifest blob. It is nil when the
// branch ref or its manifest ref is absent, both normal early in a
// branch's life.
func snapshotManifest(ctx context.Context, bare, branch string) (*manifest.Manifest, error) {
	if branch == "" {
		return nil, nil
	}
	if _, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch)); err != nil || !found {
		return nil, nil
	}
	mRef, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, nil
	}
	blobSHA, err := gitOut(ctx, bare, "rev-parse", "--verify", "--quiet", mRef)
	if err != nil {
		return nil, nil
	}
	body, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-p", blobSHA).Output()
	if err != nil {
		return nil, err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func gitOut(ctx context.Context, bare string, args ...string) (string, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// reviewETag hashes the inputs that determine a review snapshot, the
// versions as h hands them out (v<n> versions): the review's record
// version, its op-log version, the op-log versions and record versions of
// the other reviews its manifest lists (their LGTMs gate the stack's land
// and their threads and titles feed the page's stack rail), the branch
// manifest blob, and the .gitstack tree on baseBranch (the landing policy
// there decides every land capability; the caller's access, which lives
// outside git, is folded in by the app). The result is quoted, as an ETag
// is on the wire.
//
// It also returns the stack's stored ready line, which it hashes, so the
// snapshot resolves the line without reading it again.
func reviewETag(ctx context.Context, h *store.Handle, bare, reviewID, branch, baseBranch, version string) (etag, readyLine string, err error) {
	var stack []string
	for _, id := range branchManifestReviewIDs(ctx, bare, branch) {
		if id != reviewID {
			stack = append(stack, id)
		}
	}
	opVersions, err := h.OpVersions(ctx, append([]string{reviewID}, stack...))
	if err != nil {
		return "", "", err
	}
	metaVersions, err := h.ReviewVersions(ctx, stack)
	if err != nil {
		return "", "", err
	}

	sum := sha256.New()
	sum.Write([]byte("meta:"))
	sum.Write([]byte(version))
	sum.Write([]byte("\n"))

	writeOpVersion(sum, "user:", opVersions[reviewID])
	for _, stackReviewID := range stack {
		writeOpVersion(sum, "stack-user:", opVersions[stackReviewID])
		sum.Write([]byte("stack-meta:"))
		sum.Write([]byte(stackReviewID + " " + metaVersions[stackReviewID]))
		sum.Write([]byte("\n"))
	}

	manifestBlob := ""
	if branch != "" {
		if mRef, err := refs.ManifestRef(branch); err == nil {
			sha, err := refs.ReadTip(ctx, bare, mRef)
			if err == nil {
				manifestBlob = sha
			} else if !errors.Is(err, refs.ErrNoSuchRef) {
				return "", "", err
			}
		}
	}
	sum.Write([]byte("manifest:"))
	sum.Write([]byte(manifestBlob))
	sum.Write([]byte("\n"))

	// The ready line lives beside the records, and moving it changes
	// which reviews of the stack the page shows as ready.
	if readyLine, err = readyLineOf(ctx, h, branch); err != nil {
		return "", "", err
	}
	sum.Write([]byte("ready:"))
	sum.Write([]byte(readyLine))
	sum.Write([]byte("\n"))

	// A missing .gitstack directory or an unborn base branch is simply "".
	policyTree := ""
	if baseBranch != "" {
		policyTree, _ = gitOut(ctx, bare, "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+baseBranch+":.gitstack")
	}
	sum.Write([]byte("policy:"))
	sum.Write([]byte(policyTree))

	return `"` + hex.EncodeToString(sum.Sum(nil)[:16]) + `"`, readyLine, nil
}

// snapshotReadyThrough is line, the branch's ready line, resolved against its open
// reviews (siblings) in the order of m, its manifest; with no manifest,
// in their recorded positions.
func snapshotReadyThrough(line string, m *manifest.Manifest, siblings []store.Record) string {
	open := map[string]store.Review{}
	for _, r := range siblings {
		open[r.Review.ReviewID] = *r.Review
	}
	var ordered []store.Review
	if m != nil {
		for _, row := range m.Reviews {
			if r, ok := open[row.ReviewID]; ok {
				ordered = append(ordered, r)
			}
		}
	} else {
		for _, r := range siblings {
			ordered = append(ordered, *r.Review)
		}
		slices.SortStableFunc(ordered, func(a, b store.Review) int { return a.PositionInStack - b.PositionInStack })
	}
	return resolveReadyLine(line, ordered)
}

// writeOpVersion hashes a review's op-log version one line at a time under
// label; a review with no ops adds nothing.
func writeOpVersion(h hash.Hash, label, version string) {
	if version == "" {
		return
	}
	for _, line := range strings.Split(version, "\n") {
		h.Write([]byte(label))
		h.Write([]byte(line))
		h.Write([]byte("\n"))
	}
}

func branchManifestReviewIDs(ctx context.Context, bare, branch string) []string {
	if branch == "" {
		return nil
	}
	mRef, err := refs.ManifestRef(branch)
	if err != nil {
		return nil
	}
	sha, err := refs.ReadTip(ctx, bare, mRef)
	if err != nil {
		return nil
	}
	body, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-p", sha).Output()
	if err != nil {
		return nil
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(m.Reviews))
	for _, row := range m.Reviews {
		if row.ReviewID != "" {
			ids = append(ids, row.ReviewID)
		}
	}
	return ids
}

// displayForComment places a comment's anchor on viewTree: the viewed
// patchset's tree for a new-side anchor, its default diff base's tree for
// an old-side one. An old-side line is a line of the base, so it is carried
// from the base it was written against to the base the view is drawn
// against the same way a new-side line is carried between tips: unchanged
// when the base is, shifted past changes above it, outdated when the base
// changed the line itself, stale when the file left the base.
func displayForComment(ctx context.Context, a ops.Anchor, viewTree string, gitOps *execGitOps, cache *treeCache) diffmap.DisplayPosition {
	if a.Kind == ops.AnchorChange {
		return diffmap.DisplayPosition{Status: diffmap.StatusActive}
	}
	if a.CommitSHA == "" || (viewTree == "" && a.IsOld()) {
		return diffmap.AnchorLost()
	}
	anchorTree, err := cache.treeOf(ctx, a.CommitSHA)
	if err != nil || anchorTree == "" {
		return diffmap.AnchorLost()
	}
	dp, err := diffmap.Map(ctx, a, anchorTree, viewTree, gitOps)
	if err != nil {
		return diffmap.AnchorLost()
	}
	if a.IsOld() && dp.File != "" {
		dp.Side = string(ops.SideOld)
	}
	return dp
}

// defaultBaseTree is the tree of the base the review page draws the viewed
// patchset's diff against by default (diffBaseOptions' default: the parent
// review's tip mid-stack, the base branch's merge-base at the bottom), so
// an old-side display lines up with the left side the page shows. It is ""
// when there is no patchset or the base cannot be read.
func defaultBaseTree(ctx context.Context, bare, reviewID string, rev *store.Review, m *manifest.Manifest, ps *store.Patchset) string {
	if ps == nil {
		return ""
	}
	options, err := diffBaseOptions(ctx, bare, reviewID, &gitserver.DiffReview{
		BranchName:      rev.BranchName,
		BaseBranch:      rev.BaseBranch,
		Origin:          rev.Origin,
		PositionInStack: rev.PositionInStack,
		Patchsets:       rev.Patchsets,
		Manifest:        m,
	}, *ps)
	if err != nil {
		log.Warn("review snapshot: old-side comments have no diff base", "review", reviewID, "err", err)
		return ""
	}
	for _, o := range options {
		if o.IsDefault {
			return o.BaseTreeSHA
		}
	}
	return ""
}

// treeCache memoizes commit-to-tree lookups for one snapshot.
type treeCache struct {
	bare string
	m    map[string]string
}

func newTreeCache(bare string) *treeCache {
	return &treeCache{bare: bare, m: map[string]string{}}
}

func (c *treeCache) treeOf(ctx context.Context, commitSHA string) (string, error) {
	if t, ok := c.m[commitSHA]; ok {
		return t, nil
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: c.bare}, "rev-parse", commitSHA+"^{tree}").Output()
	if err != nil {
		c.m[commitSHA] = ""
		return "", fmt.Errorf("rev-parse %s^{tree}: %w", commitSHA, err)
	}
	tree := strings.TrimSpace(string(out))
	c.m[commitSHA] = tree
	return tree, nil
}

// execGitOps is diffmap's git access over one repo.
type execGitOps struct{ bare string }

func (e *execGitOps) NameStatus(ctx context.Context, oldTree, newTree string) ([]byte, error) {
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: e.bare}, "diff", "--no-ext-diff", "--no-textconv", "-M", "--name-status", "-z", oldTree, newTree).Output()
}

func (e *execGitOps) LsTreeFile(ctx context.Context, treeSHA, path string) (bool, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: e.bare}, "cat-file", "-e", treeSHA+":"+path)
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (e *execGitOps) DiffFile(ctx context.Context, oldT, newT, oldPath, newPath string) ([]byte, error) {
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: e.bare}, "diff", "--no-ext-diff", "--no-textconv", "-M", "--unified=0",
		oldT, newT, "--", literalPathspec(oldPath), literalPathspec(newPath)).Output()
}
