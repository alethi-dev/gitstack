package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleReviewsAbandon serves POST /api/v1/reviews/{review_id}/abandon. The
// review's author or a repo owner may abandon it. The git side drops the
// review from its stack in one locked operation (gitserver.Stacks.Abandon)
// and mirrors the branch move it made; the live events, the stack's fixes
// autoclose and the response stay here.
func (s *Server) handleReviewsAbandon(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	if !s.abandonOne(w, r, repoRec, reviewID, req.Reason) {
		return
	}
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
}

// handleReviewsAbandonStack serves POST
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/abandon_stack: it abandons
// every open review in the review's stack, top first, so each abandon drops
// the stack's top and none hands its commits to a review above. Repo owners
// may abandon any stack; anyone else only a stack whose every open review
// they wrote. A failure part way leaves the reviews above it abandoned and
// says which review stopped it.
func (s *Server) handleReviewsAbandonStack(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	stack, err := s.openStackOf(r.Context(), repoRec, reviewID)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "load", err)
		return
	case len(stack) == 0:
		writeErr(w, 409, "not_open", "review is not open")
		return
	}
	u := ctxUser(r)
	if !callerOwnsRepo(repoRec, u) {
		for _, rev := range stack {
			if u == nil || rev.AuthorULID != u.ULID {
				writeErr(w, 403, "not_author_or_admin", "only a repo owner may abandon a stack with someone else's reviews")
				return
			}
		}
	}
	for i := len(stack) - 1; i >= 0; i-- {
		if !s.abandonOne(w, r, repoRec, stack[i].ReviewID, req.Reason) {
			return
		}
	}
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
}

// abandonOne abandons reviewID as the request's user and publishes the
// stack change. On a refusal it writes the error response and returns
// false.
func (s *Server) abandonOne(w http.ResponseWriter, r *http.Request, repoRec *registry.Repo, reviewID, reason string) bool {
	authorULID, _ := AuthorULID(r.Context())
	// A scoped token abandons only its user's own reviews: the owner's
	// right to abandon anyone's is not one a token carries.
	_, scoped := scopedOf(r)
	result, err := s.gitStacks().Abandon(r.Context(), gitserver.AbandonRequest{
		Repo:      repoRec.RepoID(),
		ReviewID:  reviewID,
		Reason:    reason,
		ActorULID: authorULID,
		ByOwner:   !scoped && callerOwnsRepo(repoRec, ctxUser(r)),
	})
	if err != nil {
		writeStackErr(r.Context(), w, "abandon", err)
		return false
	}
	for _, ps := range result.Patchsets {
		s.publishReviewEventOnBranch(repoRec.RepoID(), result.Branch,
			ps.ReviewID, "review.updated",
			map[string]any{
				"review_id": ps.ReviewID,
				"patchset":  ps.Num,
				"kind":      ps.Kind,
			})
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), result.Branch,
		reviewID, "review.abandoned",
		map[string]any{"review_id": reviewID})
	s.publishReviewEventOnBranch(repoRec.RepoID(), result.Branch,
		reviewID, "review.stack_changed",
		map[string]any{"branch": result.Branch, "review_id": reviewID})

	// Abandoning the last open review can complete the stack too (issue links
	// close only when every review is landed or abandoned, and at least one
	// landed). Same detached, deadline-bound pattern as the land path.
	actor := s.issueActor(r)
	s.queueStackCloses(repoRec, result.Branch, result.Completed, actor)
	return true
}

// openStackOf is the open reviews of reviewID's stack, bottom first, in the
// branch manifest's order. It is empty when reviewID is not open.
func (s *Server) openStackOf(ctx context.Context, repoRec *registry.Repo, reviewID string) ([]*store.Review, error) {
	record, err := s.reviews.Review(ctx, repoID(repoRec), reviewID)
	if err != nil {
		return nil, err
	}
	rev := &record.Review
	if rev.Status != store.StatusOpen {
		return nil, nil
	}
	view, err := s.reviews.Stack(ctx, repoID(repoRec), rev.BranchName)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*store.Review, len(view.Reviews))
	for i := range view.Reviews {
		byID[view.Reviews[i].Review.ReviewID] = &view.Reviews[i].Review
	}
	var out []*store.Review
	if view.Manifest != nil {
		for _, row := range view.Manifest.Reviews {
			if r, ok := byID[row.ReviewID]; ok && r.Status == store.StatusOpen {
				out = append(out, r)
			}
		}
	}
	if len(out) == 0 {
		// A review the manifest does not list stands alone.
		out = append(out, rev)
	}
	return out, nil
}

// callerOwnsRepo reports whether u owns the repo (an owner, an owner
// collaborator, or a site admin).
func callerOwnsRepo(rec *registry.Repo, u *users.User) bool {
	return u != nil && reviewpolicy.IsRepoOwner(rec, u)
}
