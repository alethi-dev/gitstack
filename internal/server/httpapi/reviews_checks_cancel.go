package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/cirun"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// runLister is the GitHub App provider's Actions runs list, nil when the
// provider has none.
func (s *Server) runLister() githubapp.ActionsRunLister {
	lister, _ := githubapp.Current(s.ghAppProvider).(githubapp.ActionsRunLister)
	return lister
}

// checksCancelable reports whether GitStack can cancel the CI it started
// for reviews in rec: GitHub Actions (githubCancelable), or a CI
// integration's builds (connectorsCancelable).
func (s *Server) checksCancelable(rec *registry.Repo) bool {
	return s.githubCancelable(rec) || s.connectorsCancelable(rec)
}

// githubCancelable reports whether the repo mirrors to GitHub through an
// App whose provider lists and cancels workflow runs.
func (s *Server) githubCancelable(rec *registry.Repo) bool {
	return rec != nil && rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled &&
		s.workflowRunner() != nil && s.runLister() != nil
}

// connectorsCancelable reports whether rec has CI integrations whose
// builds GitStack asks for through the request queue, which records the
// build each delivery started.
func (s *Server) connectorsCancelable(rec *registry.Repo) bool {
	return rec != nil && rec.CIIntegrations > 0 && s.integrations != nil && s.ciRequests != nil
}

// startedRun reports whether run is CI GitStack started for a review on
// branch at tip: still going (not completed), at tip, and either the
// policy's dispatch workflow dispatched on branch (startChecks) or any run
// on the review's CI branch (gs review ci).
func startedRun(run githubapp.ActionsRun, branch, ciBranch, dispatch, tip string) bool {
	if run.Status == "completed" || run.HeadSHA != tip {
		return false
	}
	if run.HeadBranch == ciBranch {
		return true
	}
	return run.HeadBranch == branch && run.Event == "workflow_dispatch" && dispatch != "" &&
		(run.Path == ".github/workflows/"+dispatch || strings.HasSuffix(run.Path, "/"+dispatch) ||
			strconv.FormatInt(run.WorkflowID, 10) == dispatch)
}

// cancelledRun is one run a cancel stopped, as the response lists it: a
// GitHub Actions workflow run (RunID, Workflow), or a build of a CI
// integration (Integration, Kind, ExternalID: a Buildkite build number, a
// webhook builder's delivery id).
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
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/checks/cancel. It cancels
// the CI GitStack started on the review's latest tip. On GitHub Actions,
// through the mirror's GitHub App: the policy's dispatch workflow on the
// review's branch (startChecks: a land, automerge, Run checks) and the runs
// on its CI branch (gs review ci). Runs GitHub started on its own (a push
// trigger on the review branch) are left alone. On each CI integration
// (Buildkite, a webhook builder), the builds its requests for the tip
// started, through the connector's Cancel (cancelReviewBuilds). Then it
// forgets that it
// started the tip (the dispatch window, a CI push, a checks intent waiting
// on the mirror), so Run checks can start it again, and when it stopped a
// run on the CI branch it retires the CI request too, so gs review ci
// pushes the tip afresh. It answers what it cancelled; nothing running is
// a success with an empty list.
//
// On a contributor's lane, or a pull request's review, it also withdraws
// the writer's approval of the tip's CI (laneci, ci_approval_withdrawn)
// and retires its CI request even when no run was going yet, so the tip
// runs again only on a new approval.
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
	onGitHub, onConnectors := s.githubCancelable(rec), s.connectorsCancelable(rec)
	if !onGitHub && !onConnectors {
		writeErr(w, 409, "ci_unavailable", "this repo has no GitHub mirror or CI integration, so there is no CI to cancel")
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
	policy, err := s.loadChecksPolicy(ctx, rec)
	if err != nil {
		writeInternalErr(r.Context(), w, "landing_policy", err)
		return
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	cancelled := []cancelledRun{}
	stoppedCI := false
	if onGitHub {
		ciBranch := githubapp.CIBranchPrefix + reviewID
		runs, err := s.runLister().ListActionsRuns(ctx, rec.GitHubLink, tip)
		if err != nil {
			writeActionsErr(w, "checks_cancel_failed", "listing the workflow runs failed", err, map[string]any{"review_id": reviewID, "tip_sha": tip})
			return
		}
		actions := s.githubActions()
		for _, run := range runs {
			if !startedRun(run, rev.BranchName, ciBranch, policy.Dispatch, tip) {
				continue
			}
			if _, err := actions.Cancel(ctx, githubactions.Integration(*rec, policy.Dispatch), connect.Run{ExternalID: strconv.FormatInt(run.ID, 10), CommitSHA: tip}); err != nil {
				// A run that finished meanwhile is GitHub's 409: nothing to stop.
				if errors.Is(err, connect.ErrNotRunning) {
					continue
				}
				writeActionsErr(w, "checks_cancel_failed", "cancelling workflow run "+strconv.FormatInt(run.ID, 10)+" failed", err,
					map[string]any{"review_id": reviewID, "tip_sha": tip, "run_id": run.ID, "cancelled": cancelled})
				return
			}
			stoppedCI = stoppedCI || run.HeadBranch == ciBranch
			cancelled = append(cancelled, cancelledRun{RunID: run.ID, Name: run.Name, Workflow: run.Path, Event: run.Event,
				Branch: run.HeadBranch, Status: run.Status, URL: run.HTMLURL})
		}
	}
	if onConnectors {
		stopped, err := s.cancelReviewBuilds(ctx, rec, reviewID, tip)
		cancelled = append(cancelled, stopped...)
		if err != nil {
			writeErrDetails(w, 502, "checks_cancel_failed", "cancelling a build failed: "+err.Error(),
				map[string]any{"review_id": reviewID, "tip_sha": tip, "error": err.Error(), "cancelled": cancelled})
			return
		}
	}
	withdrawn := false
	if refs.IsLaneKey(rev.BranchName) || rev.Origin == "github-pr" {
		// A lane's cancel takes its CI approval back: its CI branch goes
		// whether or not a run was going on it yet, and the tip needs a
		// writer's approval to run again. So does a pull request's, whose
		// CI services build only an approved tip.
		by := ""
		if u := ctxUser(r); u != nil {
			by = u.ULID
		}
		if withdrawn, err = s.laneCI.Cancel(ctx, rec.ID, reviewID, tip, by); err != nil {
			writeInternalErr(r.Context(), w, "lane_ci_approval", err)
			return
		}
		if !stoppedCI {
			requested, err := s.github.CIRequests(ctx, rec.RepoID())
			stoppedCI = err == nil && requested[reviewID] == tip
		}
	}
	s.forgetChecksStarted(ctx, rec, reviewID, tip, stoppedCI)
	s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, tip)
	log.InfoContext(ctx, "checks cancelled", "repo", rec.QualifiedName(), "review", reviewID, "tip", tip, "runs", len(cancelled),
		"lane_approval_withdrawn", withdrawn)
	resp := map[string]any{"review_id": reviewID, "tip_sha": tip, "cancelled": cancelled}
	if withdrawn {
		resp["ci_approval_withdrawn"] = true
	}
	writeJSON(w, 200, resp)
}

// cancelReviewBuilds stops the builds rec's CI integrations started for
// review reviewID at tip, through each connector's Cancel: a request still
// queued is dropped before it is sent, and a delivered one has its build
// cancelled. A build that already finished is left out. Each stopped
// build's check is recorded as the connector answered it (Buildkite's
// build reads no result at once). It answers what it stopped, and on a
// failure what it stopped before it.
func (s *Server) cancelReviewBuilds(ctx context.Context, rec *registry.Repo, reviewID, tip string) ([]cancelledRun, error) {
	ints, err := s.repoCIIntegrations(ctx, rec)
	if err != nil {
		return nil, err
	}
	var out []cancelledRun
	for _, in := range ints {
		ci, ok := s.ciConnector(in.Kind)
		if !ok {
			continue
		}
		reqs, err := s.ciRequests.ForCommit(ctx, in.ID, tip)
		if err != nil {
			return out, err
		}
		for _, r := range reqs {
			if r.Event != cirequests.EventReview || (r.ReviewID != "" && r.ReviewID != reviewID) {
				continue
			}
			entry := cancelledRun{Name: ci.Label(), Event: r.Event, Branch: strings.TrimPrefix(r.Ref, "refs/heads/"),
				Integration: in.ID, Kind: in.Kind, ExternalID: r.ExternalID, URL: r.URL}
			switch {
			case r.State == cirequests.StatePending:
				if err := s.ciRequests.Drop(ctx, r, "cancelled before it was sent"); err != nil {
					return out, err
				}
				entry.Status = "queued"
				out = append(out, entry)
				continue
			case r.State != cirequests.StateDone || r.ExternalID == "":
				continue
			}
			run, err := ci.Cancel(ctx, connectIntegration(*rec, in), connect.Run{ExternalID: r.ExternalID, CommitSHA: tip, Ref: r.Ref, URL: r.URL})
			if errors.Is(err, connect.ErrNotRunning) {
				continue
			}
			if err != nil {
				s.noteConnectorErr(ctx, in, err)
				return out, errors.New(integrationLabel(ci, in) + ": " + err.Error())
			}
			if run.CheckName != "" {
				entry.Name = run.CheckName
				s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: tip, CheckName: run.CheckName, Outcome: run.Outcome,
					URL: run.URL, ExternalID: run.ExternalID, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, UpdatedAt: run.UpdatedAt})
			}
			if run.URL != "" {
				entry.URL = run.URL
			}
			entry.Status = "running"
			out = append(out, entry)
		}
	}
	return out, nil
}

// forgetChecksStarted drops what says GitStack started CI on rec's tip:
// the dispatch window (so startChecks starts it again), a CI request's
// push, and a checks intent still waiting on the mirror push. With
// retireCI it also retires reviewID's CI request at tip (cirun.Retire).
func (s *Server) forgetChecksStarted(ctx context.Context, rec *registry.Repo, reviewID, tip string, retireCI bool) {
	key := checksDispatchKey(rec, tip)
	s.checksStarted.Take(ctx, key)
	s.ciPushed.Take(ctx, key)
	s.checksOnMirror.Take(ctx, key)
	if retireCI && s.mirror != nil {
		cirun.Retire(ctx, s.github, *rec, s.mirror, reviewID, tip)
	}
}

// writeActionsErr answers a GitHub Actions call that failed: the App
// lacking the Actions permission is the repo admin's to fix (409
// actions_forbidden); anything else is GitHub's refusal or an outage, a
// 502 under the caller's code.
func writeActionsErr(w http.ResponseWriter, code, what string, err error, details map[string]any) {
	if errors.Is(err, githubapp.ErrActionsForbidden) {
		details["required_action"] = "grant the GitStack GitHub App the Actions read and write permission on the repository"
		writeErrDetails(w, 409, "actions_forbidden", err.Error(), details)
		return
	}
	details["error"] = err.Error()
	writeErrDetails(w, 502, code, what+": "+err.Error(), details)
}
