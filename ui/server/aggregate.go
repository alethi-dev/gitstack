package server

import (
	"context"
	"fmt"
	"sort"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// LoadOpenReviewsByBranch reads every open review in ns/name and groups them
// by branch, branches sorted alphabetically and each branch's reviews ordered
// bottom-up by position-in-stack. Mirrors the React groupReviewsByBranch
// helper so the server-rendered output matches the deleted SPA.
func LoadOpenReviewsByBranch(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID) (*views.OpenReviewsByBranch, error) {
	ns, name := repo.Namespace, repo.Name
	recs, err := reviews.ListReviews(ctx, repo, store.Filter{
		Repo:   ns + "/" + name,
		Status: store.StatusOpen,
	})
	if err != nil {
		return nil, err
	}
	byBranch := map[string]*views.BranchGroup{}
	for _, r := range reviewsOf(recs) {
		grp, ok := byBranch[r.BranchName]
		if !ok {
			grp = &views.BranchGroup{BranchName: r.BranchName, AuthorULID: r.AuthorULID}
			byBranch[r.BranchName] = grp
		}
		grp.Reviews = append(grp.Reviews, openRowFrom(r))
	}
	out := &views.OpenReviewsByBranch{}
	for _, grp := range byBranch {
		sort.Slice(grp.Reviews, func(i, j int) bool {
			return grp.Reviews[i].PositionInStack < grp.Reviews[j].PositionInStack
		})
		for i := range grp.Reviews {
			grp.Reviews[i].StackSize = len(grp.Reviews)
		}
		out.Branches = append(out.Branches, *grp)
	}
	sort.Slice(out.Branches, func(i, j int) bool {
		return out.Branches[i].BranchName < out.Branches[j].BranchName
	})
	return out, nil
}

// reviewsOf is the reviews in recs.
func reviewsOf(recs []gitserver.ReviewRecord) []*store.Review {
	out := make([]*store.Review, len(recs))
	for i := range recs {
		out[i] = &recs[i].Review
	}
	return out
}

// openRowFrom projects a stored Review into the templ-ready OpenReviewRow,
// resolving the latest patchset (highest Num) for the badge.
func openRowFrom(r *store.Review) views.OpenReviewRow {
	latestNum, latestKind, latestTipSHA, latestAt := 0, store.PatchsetKindInitial, "", ""
	for _, p := range r.Patchsets {
		if p.Num > latestNum {
			latestNum, latestKind, latestTipSHA, latestAt = p.Num, p.Kind, p.TipSHA, p.CreatedAt
		}
	}
	return views.OpenReviewRow{
		ReviewID:        r.ReviewID,
		BranchName:      r.BranchName,
		Title:           r.Title,
		AuthorULID:      r.AuthorULID,
		PositionInStack: r.PositionInStack,
		Status:          r.Status,
		LatestPatchset:  latestNum,
		LatestKind:      latestKind,
		TipSHA:          latestTipSHA,
		UpdatedAt:       latestAt,
		Origin:          r.Origin,
		OriginRef:       r.OriginRef,
		LeftOff:         leftOff(r),
	}
}

// LoadBranchStack joins the branch's manifest with each review's metadata,
// ordered bottom-up (position 1 first, HEAD last) per the manifest's review
// list. Mirrors the deleted React BranchStackView ordering. HasManifest is
// false when the branch has no manifest ref yet, in which case the page still
// renders an empty-state. diffs sizes each review's diff summary.
func LoadBranchStack(ctx context.Context, reviews gitserver.ReviewReads, diffs gitserver.Diffs, repo gitserver.RepoID, branch string) (*views.BranchStack, error) {
	out, _, err := loadBranchStack(ctx, reviews, diffs, repo, branch)
	return out, err
}

// loadBranchStack is LoadBranchStack plus the git side's stack it was built
// from.
func loadBranchStack(ctx context.Context, reviews gitserver.ReviewReads, diffs gitserver.Diffs, repo gitserver.RepoID, branch string) (*views.BranchStack, gitserver.StackView, error) {
	ns, name := repo.Namespace, repo.Name
	out := &views.BranchStack{BranchName: branch}
	sv, err := reviews.Stack(ctx, repo, branch)
	if err != nil {
		return nil, gitserver.StackView{}, err
	}

	// The stack description is branch-scoped state independent of the
	// manifest, so it renders even before the first review is carved. It is
	// optional garnish: a bad blob degrades to "not shown" with a warning
	// (the git side logs one it cannot load) instead of failing the whole
	// branch page.
	if sv.Description != "" {
		rendered, err := markdown.Render("stack:"+ns+"/"+name+"/"+branch, sv.Description)
		if err != nil {
			log.WarnContext(ctx, "ui branch stack description", "branch", branch, "err", fmt.Errorf("render stack description: %w", err))
		} else {
			out.Description = sv.Description
			out.DescriptionHTML = rendered
		}
	}
	if sv.Manifest == nil {
		// No manifest ref yet → empty stack, but the page still renders.
		return out, sv, nil
	}
	out.HasManifest = true

	byID := map[string]*store.Review{}
	for i := range sv.Reviews {
		byID[sv.Reviews[i].Review.ReviewID] = &sv.Reviews[i].Review
	}
	baseSHA := ""
	for _, manifestRow := range sv.Manifest.Reviews {
		r, ok := byID[manifestRow.ReviewID]
		if !ok {
			baseSHA = manifestRow.TipSHA
			continue
		}
		reviewRow := openRowFrom(r)
		attachStackDiffSummary(ctx, diffs, repo, baseSHA, manifestRow.TipSHA, r.BaseBranch, &reviewRow)
		out.Reviews = append(out.Reviews, reviewRow)
		baseSHA = manifestRow.TipSHA
	}
	out.BaseBranch = sv.BaseBranch
	out.ReadyThrough = sv.ReadyThrough
	markReadyRows(out.Reviews, sv.ReadyThrough)
	// StackSize is the count of reviews actually resolved from the manifest,
	// matching the React ordered.length used for the "R<n>/<size>" badge.
	for i := range out.Reviews {
		out.Reviews[i].StackSize = len(out.Reviews)
	}
	out.Uncovered = uncoveredSegmentView(branch, sv.Uncovered)
	return out, sv, nil
}

// markReadyRows sets Ready on the open rows of a stack (rows, in manifest
// order) at or below its ready line, readyThrough.
func markReadyRows(rows []views.OpenReviewRow, readyThrough string) {
	var open []*store.Review
	var at []int
	for i, r := range rows {
		if r.Status == store.StatusOpen {
			open = append(open, &store.Review{ReviewID: r.ReviewID, Origin: r.Origin})
			at = append(at, i)
		}
	}
	for j, ready := range store.ReadyFlags(open, readyThrough) {
		rows[at[j]].Ready = ready
	}
}

// uncoveredSegmentView is the page's form of a branch's uncovered segment
// (zero for none).
func uncoveredSegmentView(branch string, seg *gitserver.Segment) views.UncoveredCommitSegment {
	if seg == nil {
		return views.UncoveredCommitSegment{}
	}
	subject := seg.Subject
	if subject == "" {
		subject = "(no commit message)"
	}
	return views.UncoveredCommitSegment{
		BranchName:    branch,
		BaseSHA:       seg.BaseSHA,
		TipSHA:        seg.TipSHA,
		ShortSHA:      shortSHAForUI(seg.TipSHA),
		CommitCount:   seg.Commits,
		LatestSubject: subject,
	}
}

// loadStackDescription reads the branch's stack-level description and
// renders it to sanitized HTML. Absent description returns ("",
// "", nil); a genuine store or render failure surfaces as an error.
func loadStackDescription(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, branch string) (raw, html string, err error) {
	ns, name := repo.Namespace, repo.Name
	d, err := reviews.StackDescription(ctx, repo, branch)
	if err != nil || d == "" {
		return "", "", err
	}
	rendered, err := markdown.Render("stack:"+ns+"/"+name+"/"+branch, d)
	if err != nil {
		return "", "", fmt.Errorf("render stack description: %w", err)
	}
	return d, rendered, nil
}

// leftOff are the reviewer keys r's own changes take off its stack's
// list, sorted.
func leftOff(r *store.Review) []string {
	var keys []string
	for key, op := range r.ReviewerOverrides {
		if op == store.OverrideRemove {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}
