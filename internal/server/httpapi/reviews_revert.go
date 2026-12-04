package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// revertStackEntry is one review of a landed stack, as the review page's
// Revert picker lists it.
type revertStackEntry struct {
	ReviewID  string `json:"review_id"`
	Title     string `json:"title"`
	MergeKind string `json:"merge_kind"`
}

// handleReviewsRevertGet serves GET
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/revert: the landed stack the
// review belongs to, base first, so the page can offer "Revert up to" any
// review in it, and the branch a revert lands into.
func (s *Server) handleReviewsRevertGet(w http.ResponseWriter, r *http.Request) {
	repoRec, reviewID, ok := revertRequestRepo(w, r)
	if !ok {
		return
	}
	stack, base, err := s.landedStackFor(r.Context(), repoRec, reviewID)
	if writeRevertLoadErr(r.Context(), w, err) {
		return
	}
	out := make([]revertStackEntry, 0, len(stack))
	for _, rev := range stack {
		out = append(out, revertStackEntry{ReviewID: rev.ReviewID, Title: rev.Title, MergeKind: rev.LandedMergeKind})
	}
	writeJSON(w, 200, map[string]any{"base_branch": base, "stack": out})
}

// handleReviewsRevert serves POST
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/revert with body
// {"branch": "<name>"}: it reverts the review and every review below it in
// its landed stack onto a new branch, as a revert stack (one "Revert:
// <title>" review per landed review) the caller lands like any other. The
// response names the branch and its reviews, bottom first.
func (s *Server) handleReviewsRevert(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	repoRec, reviewID, ok := revertRequestRepo(w, r)
	if !ok {
		return
	}
	stack, base, err := s.landedStackFor(r.Context(), repoRec, reviewID)
	if writeRevertLoadErr(r.Context(), w, err) {
		return
	}
	var targets []revertplan.Target
	for _, rev := range stack {
		targets = append(targets, revertplan.Target{
			ReviewID:      rev.ReviewID,
			Title:         rev.Title,
			Status:        rev.Status,
			MergeKind:     rev.LandedMergeKind,
			LandedSHA:     rev.LandedCommitSHA,
			LandedBaseSHA: rev.LandedBaseSHA,
			LandedAt:      rev.LandedAt,
		})
		if rev.ReviewID == reviewID {
			break
		}
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = revertplan.BranchName(targets)
	}
	actor, _ := AuthorULID(r.Context())
	res, err := s.gitStacks().Revert(r.Context(), gitserver.RevertRequest{
		Repo:       repoRec.RepoID(),
		Branch:     branch,
		BaseBranch: base,
		Targets:    targets,
		ActorULID:  actor,
	})
	if err != nil {
		writeStackErr(r.Context(), w, "revert", err)
		return
	}
	top := res.ReviewIDs[len(res.ReviewIDs)-1]
	s.publishReviewEventOnBranch(repoRec.RepoID(), res.Branch,
		top, "review.stack_changed", map[string]any{"branch": res.Branch, "review_id": top})
	writeJSON(w, 200, map[string]any{
		"branch":        res.Branch,
		"review_ids":    res.ReviewIDs,
		"top_review_id": top,
	})
}

func revertRequestRepo(w http.ResponseWriter, r *http.Request) (*registry.Repo, string, bool) {
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return nil, "", false
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return nil, "", false
	}
	return repoRec, reviewID, true
}

var errNotLanded = errors.New("review is not landed")

func writeRevertLoadErr(ctx context.Context, w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
	case errors.Is(err, errNotLanded):
		writeErr(w, 409, "not_landed", "only a landed review can be reverted")
	default:
		writeInternalErr(ctx, w, "load", err)
	}
	return true
}

// landedStackFor is reviewID's landed stack, base first
// (store.LandedStack, the stack the review page's rail shows), and the
// branch it landed into.
func (s *Server) landedStackFor(ctx context.Context, repoRec *registry.Repo, reviewID string) ([]*store.Review, string, error) {
	record, err := s.reviews.Review(ctx, repoID(repoRec), reviewID)
	if err != nil {
		return nil, "", err
	}
	rev := record.Review
	if rev.Status != store.StatusLanded {
		return nil, "", errNotLanded
	}
	recs, err := s.reviews.ListReviews(ctx, repoID(repoRec), store.Filter{
		Repo:   repoQualFromRec(repoRec.Namespace, repoRec.Name),
		Branch: rev.BranchName,
		Status: store.StatusLanded,
	})
	if err != nil {
		return nil, "", err
	}
	revs := make([]*store.Review, len(recs))
	for i := range recs {
		revs[i] = &recs[i].Review
	}
	stack := store.LandedStack(revs, reviewID)
	if len(stack) == 0 {
		stack = []*store.Review{&rev}
	}
	base := rev.BaseBranch
	if base == "" {
		base = repoRec.BaseBranch()
	}
	return stack, base, nil
}
