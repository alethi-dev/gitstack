package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleReviewsCheckRerun serves POST .../reviews/{review_id}/checks/{check}/rerun
// and, with no check, POST .../reviews/{review_id}/checks/rerun ("Rerun
// all"): it sends a requested check's request again
// (docs/design/2026-12-05-policy-star-checks.md, UI: a check that errored
// or timed out has Rerun). The checks are the review's under its
// policy.star, each pinned to its builder and commit
// (checkpolicy.EvaluateRequested): one named check that finished with no
// pass (errored, failed, or stopped without a verdict), or every errored
// one, and with ?failing=1 every failed one too (gs checks rerun: a flaky
// test fails rather than errors). Each goes back to its builder through RequestChecks, on the same
// target with the same labels. Whoever may push to the stack may rerun
// (requireWriteOrOwnLane), agent tokens included. A contributor's lane or
// a pull request from a fork reruns only on the standing CI approval the
// planner asks for (approvedReady): 409 lane_ci or pr_ci otherwise.
//
// ?builder=<name> reruns only that builder's row of the named check: a
// review's advisory check (decision 17) may share a name with the base's,
// and its Rerun sends only its own builder's request. Rerun all never
// reruns an advisory check.
//
// The answer lists each rerun: the check, its builder and the new
// request's id. 409 not_rerunnable when nothing matches.
func (s *Server) handleReviewsCheckRerun(w http.ResponseWriter, r *http.Request) {
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	name := chi.URLParam(r, "check")
	rec := ctxRepo(r)
	if err := repo.Validate(rec.Namespace, rec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	ctx := r.Context()
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if err != nil {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	rev := &loaded.Review
	if rev.Status != store.StatusOpen || len(rev.Patchsets) == 0 {
		writeErr(w, 409, "not_open", reviewID+" is not open")
		return
	}
	switch approved, err := s.rerunApproved(ctx, rec, rev); {
	case err != nil:
		writeInternalErr(ctx, w, "lane_ci_approval", err)
		return
	case !approved && rev.Origin == githubinbound.OriginGitHubPR:
		writeErr(w, 409, "pr_ci", prCIMsg)
		return
	case !approved:
		writeErr(w, 409, "lane_ci", laneCIMsg)
		return
	}
	policy, err := s.reviewChecksPolicy(ctx, rec, rev)
	if err != nil {
		writeInternalErr(ctx, w, "landing_policy", err)
		return
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	br, err := s.requestedFor(ctx, rec, []string{tip}, policy)
	if err != nil {
		writeInternalErr(ctx, w, "checks_state", err)
		return
	}
	failing := r.URL.Query().Get("failing") == "1"
	rows := rerunRows(checkpolicy.EvaluateRequested(policy, br, tip), name, r.URL.Query().Get("builder"), reviewID, failing)
	if len(rows) == 0 {
		msg := "no check of " + reviewID + " errored"
		if failing {
			msg = "no check of " + reviewID + " failed or errored"
		}
		if name != "" {
			msg = name + " has no finished run of " + reviewID + " to rerun"
		}
		writeErr(w, 409, "not_rerunnable", msg)
		return
	}
	reruns, err := s.rerunChecks(ctx, rec, rows)
	var refusal *ErrCheckRequest
	switch {
	case errors.As(err, &refusal):
		writeErr(w, 409, "check_request", refusal.Error())
		return
	case err != nil:
		writeInternalErr(ctx, w, "check_request", err)
		return
	}
	writeJSON(w, 202, map[string]any{"review_id": reviewID, "reruns": reruns})
}

// rerunApproved reports whether rev's checks may be sent again: any
// review's may, but a contributor's lane's or a fork's pull request's run
// code nobody in the repo wrote, so only as far as a maintainer's CI
// approval stands on the stack (approvedReady), as the planner asks for
// them.
func (s *Server) rerunApproved(ctx context.Context, rec *registry.Repo, rev *store.Review) (bool, error) {
	if !refs.IsLaneKey(rev.BranchName) && rev.Origin != githubinbound.OriginGitHubPR {
		return true, nil
	}
	rs, err := s.reviewWrites.ReadyReviews(ctx, repoID(rec), rev.BranchName)
	if err != nil {
		return false, err
	}
	revs := make([]*store.Review, len(rs.Reviews))
	for i := range rs.Reviews {
		revs[i] = &rs.Reviews[i]
	}
	n, _, err := s.approvedReady(ctx, rec, rev.BranchName, revs, len(revs))
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(revs, func(r *store.Review) bool { return r.ReviewID == rev.ReviewID })
	return i >= 0 && i < n, nil
}

// rerunRows are the rows of result a rerun sends again: the one named
// check of reviewID that finished with no pass (only builder's row of it
// when builder is set), or with name "" every errored check that is not
// advisory, and every failed one too when failing is set.
func rerunRows(result checkpolicy.Result, name, builder, reviewID string, failing bool) []checkpolicy.Row {
	var rows []checkpolicy.Row
	for _, row := range result.Rows {
		switch {
		case name == "" && !row.Advisory &&
			(row.State == checkpolicy.RowErrored || failing && row.State == checkpolicy.RowFailing):
		case name != "" && row.Name == name && row.Rerunnable() && (!row.PerReview() || row.Review == reviewID) &&
			(builder == "" || row.BuilderName == builder):
		default:
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// rerunChecks sends each of rows' checks to its builder again, through
// RequestChecks on its request's target with the check's labels, and
// answers each rerun's check, builder and new request id.
func (s *Server) rerunChecks(ctx context.Context, rec *registry.Repo, rows []checkpolicy.Row) ([]map[string]any, error) {
	reruns := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		prev, ok, err := s.ciRequests.GetCheckRequest(ctx, row.RequestID)
		if err != nil {
			return nil, err
		}
		spec, listed := prev.Check(row.Name)
		if !ok || !listed {
			continue
		}
		target := connect.Target{Kind: prev.Target, Review: prev.ReviewID, Base: prev.Base, SHA: prev.SHA, Stack: prev.Stack,
			Ref: prev.Ref, Before: prev.Before}
		req, err := s.RequestChecks(ctx, rec, row.BuilderID, target, []connect.CheckSpec{spec})
		if err != nil {
			return nil, err
		}
		reruns = append(reruns, map[string]any{"check": row.Name, "builder": row.BuilderName, "request": req.ID})
	}
	return reruns, nil
}
