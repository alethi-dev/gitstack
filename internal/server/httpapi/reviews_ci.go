package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ciRunnable reports whether rec mirrors to GitHub, where a GitHub
// builder's workflows run.
func (s *Server) ciRunnable(rec *registry.Repo) bool {
	return s.mirror != nil && rec != nil && rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled
}

// ciAvailable reports whether rec's reviews can have checks requested:
// it has a builder, and this server keeps check requests.
func (s *Server) ciAvailable(rec *registry.Repo) bool {
	return rec != nil && rec.CIIntegrations > 0 && s.ciRequests != nil && s.integrations != nil && s.reviewWrites != nil
}

// handleReviewsCI serves POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/ci
// (gs review ci). Every check runs as a check request the planner makes
// (docs/design/2026-12-05-policy-star-checks.md), so its result gates.
//
// On a member's review it is Run checks (handleReviewsChecksRun): the
// review's stack is evaluated now and the builders are asked for what
// policy.star wants that no request lists yet; a draft's checks start
// when it is ready (not_ready).
//
// On a contributor's lane, or a pull request's review, it is a writer's
// approval of CI on the latest tip (approveLaneCI): recorded, then the
// stack is planned, and the approved reviews' checks are requested as a
// ready review's are (approvedReady), landing nothing. The body names
// that tip in tip_sha, the one the writer saw; a review that moved past
// it answers tip_moved. A change to files CI setup reads needs
// confirm_ci_files in the body, or it answers ci_files_changed with them.
// A pull request from the repo itself needs no approval, but approving it
// does no harm. A fresh approval is withdrawn when planning fails.
//
// It answers the review, its tip, the checks it asked for now and
// already_requested when it asked for none, and on a lane checks_started
// and ci_approval.
func (s *Server) handleReviewsCI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ConfirmCIFiles bool   `json:"confirm_ci_files"`
		TipSHA         string `json:"tip_sha"`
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
	rec := ctxRepo(r)
	if err := repo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	ctx := r.Context()
	loaded, err := s.reviews.Review(ctx, rec.RepoID(), reviewID)
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case err != nil:
		writeInternalErr(ctx, w, "load", err)
		return
	}
	rev := loaded.Review
	outside := refs.IsLaneKey(rev.BranchName) || rev.Origin == "github-pr"
	if !outside {
		sent, ok := s.runReviewChecks(w, r, rec, &rev)
		if ok {
			writeJSON(w, 200, s.ciJSON(&rev, sent))
		}
		return
	}
	if rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		writeErr(w, 409, "not_open", "review is not open")
		return
	}
	if !s.ciAvailable(rec) {
		writeErr(w, 409, "ci_unavailable", "this repo has no builder, so there are no checks to run")
		return
	}
	// The approval is recorded and the stack planned under the planner's
	// lock, so a plan the policy-eval job runs meanwhile can't send the
	// approved tip's checks in between and leave this answer listing none.
	unlock, err := s.lockPlan(ctx, rec, rev.BranchName)
	if err != nil {
		writeInternalErr(ctx, w, "lock_plan", err)
		return
	}
	defer unlock()
	lane, ok := s.approveLaneCI(w, r, rec, reviewID, req.TipSHA, req.ConfirmCIFiles)
	if !ok {
		return
	}
	if lane == nil {
		writeErr(w, 409, "not_open", "review is not open")
		return
	}
	sent, _, err := s.planLocked(ctx, rec, rev.BranchName)
	if err != nil {
		if lane.fresh {
			if _, werr := s.laneCI.Cancel(context.WithoutCancel(ctx), rec.ID, reviewID, lane.approval.TipSHA, ctxUser(r).ULID); werr != nil {
				log.WarnContext(ctx, "lane CI: withdraw an approval whose checks were never asked for", "repo", rec.QualifiedName(), "review", reviewID, "err", werr)
			}
		}
		writeInternalErr(ctx, w, "plan_checks", err)
		return
	}
	s.publishReviewEventOnBranch(rec.RepoID(), rev.BranchName, reviewID,
		"review.ci_requested", map[string]any{"review_id": reviewID, "tip_sha": lane.approval.TipSHA})
	resp := s.ciJSON(&rev, sent)
	resp["checks_started"] = true
	resp["ci_approval"] = s.approvalJSON(ctx, lane)
	writeJSON(w, 200, resp)
}

// ciJSON is gs review ci's answer for rev: its tip, the names of the
// checks sent asks for, and already_requested when it asks for none.
func (s *Server) ciJSON(rev *store.Review, sent []cirequests.CheckRequest) map[string]any {
	names := []string{}
	for _, req := range sent {
		for _, c := range req.Checks {
			names = append(names, c.Name)
		}
	}
	return map[string]any{
		"review_id":         rev.ReviewID,
		"tip_sha":           rev.Patchsets[len(rev.Patchsets)-1].TipSHA,
		"branch":            rev.BranchName,
		"checks":            names,
		"already_requested": len(sent) == 0,
	}
}

// startLaneCI is a writer's land of a contributor's lane whose required
// checks have not run (checks_missing marked lane): the land's own CI
// approval, the one a writer gives with gs review ci. It records the
// lander's approval of the boundary review's tip (laneci), plans the
// lane, whose approved reviews then have their checks requested
// (approvedReady), and answers checks_started, so gs submit waits and
// lands once the checks pass. It approves only the tip the land checked
// (tip_sha in the refusal): a review a push moved since answers tip_moved,
// saying to land again. Like gs review ci, it runs a change to files CI
// setup reads only when the land confirms them (confirmCIFiles), and
// otherwise answers ci_files_changed with them; a tip whose approval
// stands was confirmed when it was approved. It returns nil for any other
// error, a stack that is not a lane, or a repo with no builder. Automerge
// never calls it: a person starts a lane's land.
func (s *Server) startLaneCI(ctx context.Context, rec *registry.Repo, branch, lander string, confirmCIFiles bool, err error) *landing.LandErr {
	var se *gitserver.StackError
	if !refs.IsLaneKey(branch) || !errors.As(err, &se) || se.Code != "checks_missing" || se.Details["lane"] != true ||
		!s.ciAvailable(rec) || s.laneCI == nil || lander == "" {
		return nil
	}
	reviewID, _ := se.Details["review_id"].(string)
	tip, _ := se.Details["tip_sha"].(string)
	if !reviewid.Valid(reviewID) || tip == "" {
		return nil
	}
	loaded, lerr := s.reviews.Review(ctx, rec.RepoID(), reviewID)
	if lerr != nil {
		return nil
	}
	rev := loaded.Review
	if n := len(rev.Patchsets); n == 0 || rev.Patchsets[n-1].TipSHA != tip {
		return &landing.LandErr{Status: 409, Code: "tip_moved",
			Msg: reviewID + " has a new patchset since this land was checked; look at it, then land again", Details: map[string]any{"review_id": reviewID}}
	}
	if lerr := s.laneLandCIFiles(ctx, rec, &rev, confirmCIFiles); lerr != nil {
		return lerr
	}
	if _, fresh, aerr := s.laneCI.Approve(ctx, rec.ID, reviewID, tip, lander); aerr != nil {
		log.WarnContext(ctx, "lane land: approve CI", "repo", rec.QualifiedName(), "review_id", reviewID, "err", aerr)
		return &landing.LandErr{Status: 502, Code: "ci_request_failed", Msg: "starting CI for " + reviewID + " failed: " + aerr.Error(),
			Details: map[string]any{"review_id": reviewID}}
	} else if fresh {
		log.InfoContext(ctx, "lane CI approved by a land", "repo", rec.QualifiedName(), "review", reviewID, "tip", tip, "by", lander)
	}
	if _, _, perr := s.planStack(ctx, rec, branch); perr != nil {
		log.WarnContext(ctx, "lane land: plan checks", "repo", rec.QualifiedName(), "review_id", reviewID, "err", perr)
		return &landing.LandErr{Status: 502, Code: "ci_request_failed", Msg: "starting CI for " + reviewID + " failed: " + perr.Error(),
			Details: map[string]any{"review_id": reviewID}}
	}
	details := map[string]any{"review_id": reviewID, "tip_sha": tip, "checks": se.Details["checks"],
		"required_action": "wait for the checks to pass, then land again"}
	return &landing.LandErr{Status: 409, Code: "checks_started",
		Msg: "the lane's required checks had not run; asked the builders for them", Details: details}
}

// laneLandCIFiles is startLaneCI's CI setup file check of rev, the land's
// boundary review at the tip it checked: nil when its approval stands,
// when the change reads no CI setup file, or when the land confirmed them;
// otherwise the ci_files_changed refusal approveLaneCI gives.
func (s *Server) laneLandCIFiles(ctx context.Context, rec *registry.Repo, rev *store.Review, confirm bool) *landing.LandErr {
	if confirm {
		return nil
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	if live, err := s.laneCI.Live(ctx, rec.ID, rev.ReviewID, tip); err != nil {
		return &landing.LandErr{Status: 500, Code: "lane_ci_approval", Msg: err.Error()}
	} else if live {
		return nil
	}
	files, err := s.laneCIFiles(ctx, rec, rev)
	if err != nil {
		return &landing.LandErr{Status: 500, Code: "ci_files", Msg: err.Error()}
	}
	if len(files) == 0 {
		return nil
	}
	return &landing.LandErr{Status: 409, Code: "ci_files_changed", Msg: rev.ReviewID + " changes the CI you are about to run",
		Details: map[string]any{"review_id": rev.ReviewID, "tip_sha": tip, "files": files,
			"required_action": "read the change to these files, then approve CI on " + rev.ReviewID + " (gs review ci " + rev.ReviewID + " --allow-ci-changes) and land again"}}
}
