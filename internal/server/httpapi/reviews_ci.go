package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/cirun"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// ciRunnable reports whether reviews in rec can request an on-demand CI run:
// CI is GitHub's, so the repo must mirror there.
func (s *Server) ciRunnable(rec *registry.Repo) bool {
	return s.mirror != nil && rec != nil && rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled
}

// handleReviewsCI serves POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/ci.
// It runs GitHub CI on the review's latest patchset tip by pushing that tip
// to the mirror as gitstack/ci/<review-id> (see package cirun), so a lower
// review of a stack can land on its own once its checks pass. Re-requesting
// the same tip is a no-op success; a newer tip replaces the branch.
//
// A repo with CI integrations (Buildkite) also asks each of them to build
// the tip, any tip of the stack, and lists their builds in builds; with no
// GitHub mirror, that is all it does.
//
// On a contributor's lane it is a writer's approval of CI on the latest tip
// (approveLaneCI): recorded, then run as a writer's land runs it
// (startLaneTipCI), landing nothing. The body names that tip in tip_sha, the
// one the writer saw; a review that moved past it answers tip_moved. The
// response adds checks_started and ci_approval. A change to files CI setup
// reads needs confirm_ci_files in the body, or it answers ci_files_changed
// with them. A pull request's review (gh-pr/<n>) is approved and run the
// same way, since its head is an outsider's code that GitHub moves: the
// approved tip goes to gitstack/ci/<id>, where the repo's own workflows
// run, so their checks count where a fork's own never do. Native reviews
// ignore tip_sha. A fresh approval whose CI never started is withdrawn when
// the request fails.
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
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	lane, ok := s.approveLaneCI(w, r, repoRec, reviewID, req.TipSHA, req.ConfirmCIFiles)
	if !ok {
		return
	}
	// A fresh approval stands only if its CI started: a failure before any
	// build or push began withdraws it, so Approve CI is offered again.
	ran := false
	if lane != nil && lane.fresh {
		defer func() {
			if ran {
				return
			}
			if _, err := s.laneCI.Cancel(context.WithoutCancel(r.Context()), repoRec.ID, reviewID, lane.approval.TipSHA, ctxUser(r).ULID); err != nil {
				log.WarnContext(r.Context(), "lane CI: withdraw an approval whose CI never started", "repo", repoRec.QualifiedName(), "review", reviewID, "err", err)
			}
		}()
	}
	approvedTip := ""
	if lane != nil {
		approvedTip = lane.approval.TipSHA
	}
	ciTip, builds, failures, hasCI, cerr := s.requestReviewCI(r.Context(), repoRec, reviewID, approvedTip)
	var refused *gitserver.Refusal
	switch {
	case errors.Is(cerr, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case errors.As(cerr, &refused):
		writeErr(w, 409, refused.Code, refused.Message)
		return
	case cerr != nil:
		writeInternalErr(r.Context(), w, "ci_request", cerr)
		return
	}
	if hasCI && len(builds) == 0 {
		writeErr(w, 502, "ci_request_failed", "starting CI for "+reviewID+" failed: "+strings.Join(failures, "; "))
		return
	}
	ran = len(builds) > 0
	if hasCI && !s.ciRunnable(repoRec) {
		s.writeConnectorCI(w, r, repoRec, reviewID, ciTip, builds, lane)
		return
	}
	if !s.ciRunnable(repoRec) {
		writeErr(w, 409, "ci_unavailable", "this repo has no CI to run: connect a CI service in its settings, or mirror it to GitHub")
		return
	}

	// The git side checks the review and records the request under its
	// repo lock; the push is queued after it lets go.
	var started *cirun.Started
	var err error
	if lane != nil {
		started, err = s.startLaneTipCI(r.Context(), repoRec, reviewID, lane.approval.TipSHA)
	} else {
		started, err = cirun.Start(r.Context(), s.github, *repoRec, s.mirror, reviewID)
	}
	var refusal *gitserver.Refusal
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	case errors.As(err, &refusal) && refusal.Code == "ci_branch_head" && hasCI:
		// GitHub runs the branch head on its own; the integrations were
		// asked to build it.
		s.writeConnectorCI(w, r, repoRec, reviewID, ciTip, builds, nil)
		return
	case errors.As(err, &refusal) && refusal.Code == "ci_branch_head":
		writeErrDetails(w, 409, refusal.Code, refusal.Message, map[string]any{"review_id": reviewID})
		return
	case errors.As(err, &refusal):
		writeErr(w, 409, refusal.Code, refusal.Message)
		return
	case err != nil:
		writeInternalErr(r.Context(), w, stepCode(err, "ci_request"), stepCause(err))
		return
	}
	tip := started.TipSHA
	// Wait on the push outside the lock, as the land path does.
	mirrorStatus := mirrorPushStatus(r.Context(), started.Ticket)
	if mirrorStatus["state"] == "failed" {
		writeErrDetails(w, 502, "ci_push_failed", "pushing "+reviewID+" to GitHub failed",
			map[string]any{"review_id": reviewID, "error": mirrorStatus["error"]})
		return
	}
	ran = true
	var rerun []int64
	if started.Already && lane != nil {
		// The tip's CI was pushed before, by an earlier approval or a
		// writer's land, so the push starts nothing: its failed runs are
		// run again under this approval instead.
		var rerr error
		if rerun, rerr = s.rerunLaneRuns(r.Context(), repoRec, reviewID, tip); rerr != nil {
			writeActionsErr(w, "ci_rerun_failed", "re-running the failed CI failed", rerr, map[string]any{"review_id": reviewID, "tip_sha": tip, "rerun": rerun})
			return
		}
	}
	if !started.Already || len(rerun) > 0 {
		// A re-request re-sends an unchanged ref, which starts nothing.
		s.noteCIPushed(repoRec, tip)
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), started.Branch, reviewID,
		"review.ci_requested", map[string]any{"review_id": reviewID, "tip_sha": tip})
	resp := map[string]any{
		"review_id":         reviewID,
		"tip_sha":           tip,
		"ci_branch":         githubapp.CIBranchPrefix + reviewID,
		"already_requested": started.Already,
		"github_mirror":     mirrorStatus,
	}
	if hasCI {
		// Additive: older gs clients print only the GitHub branch.
		resp["builds"] = builds
	}
	if lane != nil {
		resp["checks_started"] = true
		resp["ci_approval"] = s.approvalJSON(r.Context(), lane)
		if len(rerun) > 0 {
			resp["rerun"] = rerun
		}
	}
	writeJSON(w, 200, resp)
}

// writeConnectorCI answers gs review ci with the builds the CI
// integrations started or found on tip, and the approval a lane's run is
// under (nil for any other review).
func (s *Server) writeConnectorCI(w http.ResponseWriter, r *http.Request, rec *registry.Repo, reviewID, tip string, builds []ciBuild, lane *laneApproval) {
	already := true
	for _, b := range builds {
		already = already && b.Existing
	}
	s.publishReviewEventOnBranch(rec.RepoID(), "", reviewID,
		"review.ci_requested", map[string]any{"review_id": reviewID, "tip_sha": tip})
	resp := map[string]any{"review_id": reviewID, "tip_sha": tip, "already_requested": already, "builds": builds}
	if lane != nil {
		resp["checks_started"] = true
		resp["ci_approval"] = s.approvalJSON(r.Context(), lane)
	}
	writeJSON(w, 200, resp)
}

// decorateCIRunnable enriches a checks_missing refusal whose batch boundary
// is not the branch head of a mirrored repo. CI never runs on such a tip by
// itself, so waiting is not a remedy, but a CI request (gs review ci) is:
// the refusal gains ci_runnable, plus ci_requested when that exact tip was
// already requested. The code stays checks_missing, and a mirror_stale
// remedy (decorateMirrorStale) keeps its required_action. Read failures
// leave the refusal as it was.
func (s *Server) decorateCIRunnable(rec *registry.Repo, head, requested string, requestedErr error, plan *landing.Plan, lerr *landing.LandErr) {
	if lerr == nil || lerr.Code != "checks_missing" || plan == nil || len(plan.Landing) == 0 || !s.ciRunnable(rec) || lerr.Details["lane"] == true {
		return
	}
	boundary := plan.Landing[len(plan.Landing)-1]
	if len(boundary.Patchsets) == 0 || boundary.Origin == "github-pr" {
		return
	}
	tip := boundary.Patchsets[len(boundary.Patchsets)-1].TipSHA
	if head == "" || head == tip {
		return
	}
	if requestedErr != nil {
		return
	}
	if lerr.Details == nil {
		lerr.Details = map[string]any{}
	}
	lerr.Details["ci_runnable"] = true
	if requested == tip {
		lerr.Details["ci_requested"] = true
	}
	if stale, _ := lerr.Details["mirror_stale"].(bool); !stale {
		lerr.Details["required_action"] = "run CI on " + boundary.ReviewID + " (gs review ci " + boundary.ReviewID + "), then land once its checks pass"
	}
}

// startLaneCI is a writer's land of a contributor's lane whose required
// checks have not run (checks_missing marked lane): the land's own CI run,
// the one way lane code reaches GitHub before it lands. It records a CI
// request for the boundary review (gitserver.GitHub.RequestLandCI), pushes
// its tip to the mirror's CI ref (gitstack/ci/<id>), asks the push to start
// the policy's dispatch workflow there when one is set, and answers
// checks_started, so gs submit waits and lands once the checks pass. It
// runs only the tip the land checked (tip_sha in the refusal): a review a
// push moved since answers tip_moved, saying to land again, and pushes
// nothing. It returns nil
// for any other error, a stack that is not a lane, or a repo that
// does not mirror to GitHub (whose checks can never report). Automerge never
// calls it: a human starts a lane's land.
func (s *Server) startLaneCI(ctx context.Context, rec *registry.Repo, branch string, err error) *landing.LandErr {
	var se *gitserver.StackError
	if !refs.IsLaneKey(branch) || !errors.As(err, &se) || se.Code != "checks_missing" || se.Details["lane"] != true || !s.ciRunnable(rec) {
		return nil
	}
	reviewID, _ := se.Details["review_id"].(string)
	if !reviewid.Valid(reviewID) {
		return nil
	}
	tip, _ := se.Details["tip_sha"].(string)
	started, serr := s.startLaneTipCI(ctx, rec, reviewID, tip)
	var refusal *gitserver.Refusal
	if errors.As(serr, &refusal) {
		msg := refusal.Message
		if refusal.Code == "tip_moved" {
			// RequestLandCI words it for an approval; here a land checked
			// the tip, so the remedy is to land again, not to approve.
			msg = reviewID + " has a new patchset since this land was checked; look at it, then land again"
		}
		return &landing.LandErr{Status: 409, Code: refusal.Code, Msg: msg, Details: map[string]any{"review_id": reviewID}}
	}
	if serr != nil {
		log.WarnContext(ctx, "lane land: start CI", "repo", rec.QualifiedName(), "review_id", reviewID, "err", serr)
		return &landing.LandErr{Status: 502, Code: "ci_push_failed", Msg: "starting CI for " + reviewID + " failed: " + serr.Error(),
			Details: map[string]any{"review_id": reviewID}}
	}
	ciBranch := githubapp.CIBranchPrefix + reviewID
	details := map[string]any{"review_id": reviewID, "tip_sha": started.TipSHA, "checks": se.Details["checks"], "ci_branch": ciBranch,
		"required_action": "wait for the checks to pass, then land again"}
	return &landing.LandErr{Status: 409, Code: "checks_started",
		Msg: "the lane's required checks had not run; pushed it to the mirror's CI branch to run them", Details: details}
}
