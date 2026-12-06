package httpapi

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// laneCIMsg is Run checks' refusal of a contributor's lane.
const laneCIMsg = "a contributor's lane runs CI only when a maintainer lands it or approves its CI (gs review ci)"

// prCIMsg is Run checks' refusal of a pull request's review.
const prCIMsg = "a pull request's review runs CI only on a maintainer's approval of its latest tip (gs review ci)"

// handleReviewsChecksRun serves POST
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/checks/run (gs checks run,
// the review page's Run checks). It evaluates the review's stack now and
// asks the builders for every check policy.star wants that no request
// lists yet (runReviewChecks), and answers 202 with the review's tip, the
// checks it asked for now, and already_started when it asked for none.
func (s *Server) handleReviewsChecksRun(w http.ResponseWriter, r *http.Request) {
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	rec := ctxRepo(r)
	if err := repo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	ctx := r.Context()
	record, err := s.reviews.Review(ctx, rec.RepoID(), reviewID)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case err != nil:
		writeInternalErr(ctx, w, "load", err)
		return
	}
	rev := record.Review
	sent, ok := s.runReviewChecks(w, r, rec, &rev)
	if !ok {
		return
	}
	names := []string{}
	for _, req := range sent {
		for _, c := range req.Checks {
			names = append(names, c.Name)
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"review_id":       reviewID,
		"tip_sha":         rev.Patchsets[len(rev.Patchsets)-1].TipSHA,
		"branch":          rev.BranchName,
		"checks":          names,
		"already_started": len(sent) == 0,
	})
}

// runReviewChecks is Run checks for rev, a member's review: it plans rev's
// stack now (planStack) and answers the requests it made. A draft
// review's checks start when it is ready (409 not_ready). A lane's or a
// pull request's review runs checks only on a writer's approval (gs review
// ci). ok false means it answered.
func (s *Server) runReviewChecks(w http.ResponseWriter, r *http.Request, rec *registry.Repo, rev *store.Review) ([]cirequests.CheckRequest, bool) {
	ctx := r.Context()
	switch {
	case !s.ciAvailable(rec):
		writeErr(w, 409, "ci_unavailable", "this repo has no builder, so there are no checks to run")
		return nil, false
	case rev.Origin == "github-pr":
		writeErr(w, 409, "pr_ci", prCIMsg)
		return nil, false
	case refs.IsLaneKey(rev.BranchName):
		writeErr(w, 409, "lane_ci", laneCIMsg)
		return nil, false
	case rev.Status != store.StatusOpen || len(rev.Patchsets) == 0:
		writeErr(w, 409, "not_open", "review is not open")
		return nil, false
	}
	stack, err := s.reviewWrites.ReadyReviews(ctx, rec.RepoID(), rev.BranchName)
	if err != nil {
		writeInternalErr(ctx, w, "ready_reviews", err)
		return nil, false
	}
	if !stack.IsReady(rev.ReviewID) {
		writeErrDetails(w, 409, "not_ready", rev.ReviewID+" is a draft: its checks start when it is ready",
			map[string]any{"review_id": rev.ReviewID, "required_action": "gs stack ready " + rev.ReviewID})
		return nil, false
	}
	sent, _, err := s.planStack(ctx, rec, rev.BranchName)
	if err != nil {
		writeInternalErr(ctx, w, "plan_checks", err)
		return nil, false
	}
	return sent, true
}
