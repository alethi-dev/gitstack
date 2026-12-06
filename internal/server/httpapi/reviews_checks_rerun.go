package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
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
// one. Each goes back to its builder through RequestChecks, on the same
// target with the same labels. Whoever may push to the stack may rerun
// (requireWriteOrOwnLane), agent tokens included.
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
	rows := rerunRows(checkpolicy.EvaluateRequested(policy, br, tip), name, reviewID)
	if len(rows) == 0 {
		msg := "no check of " + reviewID + " errored"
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

// rerunRows are the rows of result a rerun sends again: the one named
// check of reviewID that finished with no pass, or with name "" every
// errored check.
func rerunRows(result checkpolicy.Result, name, reviewID string) []checkpolicy.Row {
	var rows []checkpolicy.Row
	for _, row := range result.Rows {
		switch {
		case name == "" && row.State == checkpolicy.RowErrored && !row.Advisory:
		case name != "" && row.Name == name && row.Rerunnable() && (!row.PerReview() || row.Review == reviewID):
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
