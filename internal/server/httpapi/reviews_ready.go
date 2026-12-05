package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// handleReviewsReady serves POST .../reviews/{review_id}/ready, which moves
// the ready line of the review's stack (docs/design/2026-12-05-policy-star-checks.md,
// The ready line). {"ready": true} marks the review and every review
// below it ready (gs stack ready); {"ready": false} leaves only the
// reviews below it ready (gs stack draft). Anyone who may push to the
// stack may move its line (requireWriteOrOwnLane), agent tokens included.
//
// The answer is the line after the move, ready_through ("" when nothing is
// ready), the line before it, ready_before, and newly_ready, the reviews
// the move made ready, bottom first. Those reviews now show on other
// people's dashboards, and their requested reviewers' queues.
func (s *Server) handleReviewsReady(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Ready *bool `json:"ready"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ready == nil {
		writeErr(w, 400, "bad_request", `body must be {"ready": true} or {"ready": false}`)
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
	res, err := s.reviewWrites.SetReadyLine(r.Context(), gitserver.ReadyLineRequest{
		Repo: repoID(repoRec), ReviewID: reviewID, Ready: *req.Ready, ActorULID: actorULID(r),
	})
	var refusal *gitserver.Refusal
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case errors.As(err, &refusal) && refusal.Code == "not_open":
		writeErr(w, 409, refusal.Code, refusal.Message)
		return
	case err != nil && writeOpRefusal(w, err):
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "set_ready_line", err)
		return
	}
	newly := make([]string, 0, len(res.NewlyReady))
	for _, rec := range res.NewlyReady {
		newly = append(newly, rec.Review.ReviewID)
	}
	lowered := res.NoLongerReady
	if lowered == nil {
		lowered = []string{}
	}
	body := map[string]any{
		"branch":          res.Branch,
		"ready_through":   res.ReadyThrough,
		"ready_before":    res.Before,
		"newly_ready":     newly,
		"no_longer_ready": lowered,
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), res.Branch, reviewID, EventReadyLine, body)
	writeJSON(w, 200, body)
}

// EventReadyLine is the live event a move of a stack's ready line
// publishes, on the moved review's, the branch's and the repo's topics.
// Its payload is the branch, ready_through and ready_before, and the
// newly_ready and no_longer_ready review ids: a subscriber that acts on
// ready reviews (a check planner) learns from it that the line moved, and
// which way. A land request that raises the line publishes it too.
const EventReadyLine = "stack.ready_line"

// publishReadyRaised publishes EventReadyLine when a land request raised
// the stack's ready line, whether the land went on (res) or was refused
// (err's details), since the raise stands either way.
func (s *Server) publishReadyRaised(repoRec *registry.Repo, branch string, res gitserver.LandResult, err error) {
	raised := res.ReadyRaised
	var se *gitserver.StackError
	if errors.As(err, &se) {
		raised, _ = se.Details["ready_raised"].(string)
	}
	if raised == "" {
		return
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), branch, raised, EventReadyLine, map[string]any{
		"branch": branch, "ready_through": raised, "raised_by_land": true,
	})
}
