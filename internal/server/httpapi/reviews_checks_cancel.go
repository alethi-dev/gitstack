package httpapi

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// checksCancelable reports whether GitStack can cancel checks it asked
// for in rec: it sends check requests to builders.
func (s *Server) checksCancelable(rec *registry.Repo) bool {
	return rec != nil && rec.CIIntegrations > 0 && s.integrations != nil && s.ciRequests != nil
}

// cancelledRun is one check request a cancel stopped, as the response
// lists it: its target (Event), its builder (Integration, Kind, Name) and
// the run the builder answered (ExternalID: a Buildkite build number, a
// webhook builder's delivery id), "queued" when it was never sent.
type cancelledRun struct {
	RunID       int64  `json:"run_id,omitempty"`
	Name        string `json:"name"`
	Workflow    string `json:"workflow,omitempty"`
	Event       string `json:"event"`
	Branch      string `json:"branch"`
	Status      string `json:"status"`
	URL         string `json:"url,omitempty"`
	Integration string `json:"integration,omitempty"`
	Kind        string `json:"kind,omitempty"`
	ExternalID  string `json:"external_id,omitempty"`
}

// handleReviewsChecksCancel serves POST
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/checks/cancel (gs review
// ci --cancel, the review page's Cancel). It cancels every unfinished
// check request of the review's stack that tests the review
// (reviewRequests): its own per-review requests and the stack's batch
// requests at or above it, through CancelChecks, for every builder kind
// (GitHub Actions, Buildkite, a webhook builder). One never sent is
// dropped; one sent has its cancel delivered to the builder. It answers
// what it cancelled; nothing running is a success with an empty list.
//
// On a contributor's lane, or a pull request's review, it also withdraws
// the writer's approval of the tip's CI (laneci, ci_approval_withdrawn),
// so the tip runs again only on a new approval.
//
// It holds the stack's planner lock (lockPlan) throughout and withdraws
// the approval before it cancels anything. A plan that read the approval
// before the cancel would otherwise find the cancelled requests gone and
// ask the builder for the tip's checks again, with no approval left to
// cover them.
func (s *Server) handleReviewsChecksCancel(w http.ResponseWriter, r *http.Request) {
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
	if !s.checksCancelable(rec) {
		writeErr(w, 409, "ci_unavailable", "this repo has no builder, so there is no CI to cancel")
		return
	}
	ctx := r.Context()
	record, err := s.reviews.Review(ctx, rec.RepoID(), reviewID)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "load", err)
		return
	}
	rev := record.Review
	if rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		writeErr(w, 409, "not_open", "review is not open")
		return
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	unlock, err := s.lockPlan(ctx, rec, rev.BranchName)
	if err != nil {
		writeInternalErr(ctx, w, "lock_plan", err)
		return
	}
	defer unlock()
	withdrawn := false
	if refs.IsLaneKey(rev.BranchName) || rev.Origin == "github-pr" {
		// A lane's cancel takes its CI approval back: the tip needs a
		// writer's approval to run again. So does a pull request's.
		by := ""
		if u := ctxUser(r); u != nil {
			by = u.ULID
		}
		if withdrawn, err = s.laneCI.Cancel(ctx, rec.ID, reviewID, tip, by); err != nil {
			writeInternalErr(r.Context(), w, "lane_ci_approval", err)
			return
		}
	}
	var below []string
	if stack, err := s.reviewWrites.ReadyReviews(ctx, rec.RepoID(), rev.BranchName); err == nil {
		for _, sr := range stack.Reviews {
			if sr.ReviewID == reviewID {
				break
			}
			if n := len(sr.Patchsets); n > 0 {
				below = append(below, sr.Patchsets[n-1].TipSHA)
			}
		}
	} else {
		writeInternalErr(ctx, w, "ready_reviews", err)
		return
	}
	cancelled, err := s.cancelReviewRequests(ctx, rec, rev.BranchName, reviewID, below)
	if cancelled == nil {
		cancelled = []cancelledRun{}
	}
	if err != nil {
		details := map[string]any{"review_id": reviewID, "tip_sha": tip, "error": err.Error(), "cancelled": cancelled}
		if withdrawn {
			details["ci_approval_withdrawn"] = true
		}
		writeErrDetails(w, 502, "checks_cancel_failed", "cancelling a check request failed: "+err.Error(), details)
		return
	}
	s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, tip)
	log.InfoContext(ctx, "checks cancelled", "repo", rec.QualifiedName(), "review", reviewID, "tip", tip, "requests", len(cancelled),
		"lane_approval_withdrawn", withdrawn)
	resp := map[string]any{"review_id": reviewID, "tip_sha": tip, "cancelled": cancelled}
	if withdrawn {
		resp["ci_approval_withdrawn"] = true
	}
	writeJSON(w, 200, resp)
}
