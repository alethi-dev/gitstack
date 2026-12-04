package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// laneCIMsg is Run checks' refusal of a contributor's lane.
const laneCIMsg = "a contributor's lane runs CI only when a maintainer lands it or approves its CI (gs review ci)"

// prCIMsg is Run checks' refusal of a pull request's review.
const prCIMsg = "a pull request's review runs CI only on a maintainer's approval of its latest tip (gs review ci)"

// handleReviewsChecksRun serves POST
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/checks/run. It starts the
// policy's [checks] dispatch workflow on the review's branch to test its
// latest tip (gs checks run, the review page's Run checks), and answers 202
// with that tip. The review must be the top of its stack, since a dispatch
// runs on the branch head; a lower review runs CI through gs review ci. The
// same tip is started once per window (startChecks), so asking again
// reports already_started. While the push of the tip to GitHub is still
// queued or running, it answers 202 with mirror_pending, and the push
// starts the run when it lands (mirrorPushed).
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
	// Run checks names no tip, so a CI service would build whatever head
	// the pull request has by then. A pull request's review runs CI on a
	// writer's approval of one tip (gs review ci) instead.
	var subject *store.Review
	if loaded, err := s.reviews.Review(ctx, rec.RepoID(), reviewID); err == nil {
		if loaded.Review.Origin == "github-pr" {
			writeErr(w, 409, "pr_ci", prCIMsg)
			return
		}
		subject = &loaded.Review
	}
	// With a policy.star, the checks are the review's: the check(...)
	// names of it and the open reviews below it.
	policy, err := s.reviewChecksPolicy(ctx, rec, subject)
	if err != nil {
		writeInternalErr(r.Context(), w, "landing_policy", err)
		return
	}
	if policy.Enabled && (policy.Dispatch == "" || !s.checksDispatchable(rec)) {
		// A CI service builds what it is asked to, a lane's tip too: a
		// lane runs CI only through a writer's land or CI approval, which
		// record who let it and confirm its CI setup files.
		if loaded, err := s.reviews.Review(ctx, rec.RepoID(), reviewID); err == nil && refs.IsLaneKey(loaded.Review.BranchName) {
			writeErr(w, 409, "lane_ci", laneCIMsg)
			return
		}
		if handled := s.runConnectorChecks(w, r, rec, policy, reviewID); handled {
			return
		}
	}
	if policy.Dispatch == "" {
		writeErr(w, 409, "checks_dispatch_off", "this repo does not start its checks: set dispatch under [checks] in .gitstack/policy.toml")
		return
	}
	if !s.checksDispatchable(rec) {
		writeErr(w, 409, "ci_unavailable", "this repo has no GitHub mirror, so there is no CI to run")
		return
	}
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
	if refs.IsLaneKey(rev.BranchName) {
		// A dispatch runs the workflows on GitHub's copy of the branch; a
		// lane is never on GitHub, and reaches it only through a land.
		writeErr(w, 409, "lane_ci", laneCIMsg)
		return
	}
	stack, err := s.reviews.Stack(ctx, rec.RepoID(), rev.BranchName)
	if err != nil {
		writeInternalErr(r.Context(), w, "stack", err)
		return
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	details := map[string]any{"review_id": reviewID, "tip_sha": tip}
	if tip != stack.BranchSHA {
		details["required_action"] = "run CI on " + reviewID + " with gs review ci " + reviewID
		writeErrDetails(w, 409, "not_branch_head", reviewID+" is not the head of "+rev.BranchName+", so its checks run through gs review ci", details)
		return
	}
	if !s.githubBranchAt(ctx, rec, rev.BranchName, tip) {
		if p, ok := s.mirror.PendingPush(*rec, rev.BranchName); ok && p.SHA == tip {
			// The push is on its way: the checks start when it lands.
			if err := s.checksOnMirror.Put(ctx, checksDispatchKey(rec, tip), checksIntent{Workflow: policy.Dispatch, Branch: rev.BranchName}, time.Now().Add(checksIntentTTL)); err == nil {
				if !s.githubBranchAt(ctx, rec, rev.BranchName, tip) {
					writeJSON(w, http.StatusAccepted, map[string]any{
						"review_id": reviewID, "tip_sha": tip, "branch": rev.BranchName,
						"workflow": policy.Dispatch, "checks": policy.Required, "mirror_pending": true,
					})
					return
				}
				// GitHub got it meanwhile: start the run here, unless the
				// push's own hook already took the intent and started it.
				s.checksOnMirror.Take(ctx, checksDispatchKey(rec, tip))
			}
		}
	}
	if !s.githubBranchAt(ctx, rec, rev.BranchName, tip) {
		details["required_action"] = "wait for the GitHub mirror to catch up, or run gs repo resync-github"
		writeErrDetails(w, 409, "mirror_stale", "GitHub's copy of "+rev.BranchName+" is not at "+shortTip(tip)+" yet", details)
		return
	}
	already, err := s.startChecks(ctx, rec, policy.Dispatch, rev.BranchName, tip)
	if err != nil {
		writeErrDetails(w, 409, "checks_dispatch_failed", "starting the checks failed: "+err.Error(), details)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"review_id":       reviewID,
		"tip_sha":         tip,
		"branch":          rev.BranchName,
		"workflow":        policy.Dispatch,
		"checks":          policy.Required,
		"already_started": already,
	})
}
