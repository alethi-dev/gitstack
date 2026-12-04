package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// handleReviewsAutomerge serves
// POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/automerge with body
// {"enabled": bool, "expected_tips": {...}}. It sets the per-branch automerge
// flag for the stack the review belongs to: when enabled, the server lands the
// whole stack as soon as it is eligible (all reviews approved, CI green, no
// uncovered commits).
//
// expected_tips (optional, review id to full commit id, as the land routes
// take it) pins the flag to the tips the caller saw: it must name every open
// review of the stack at its current tip (else 409 stale_tip, and nothing
// changes), the automerge land merges only those tips, and a change that
// moves a named tip or adds a review turns the flag off and records why
// (disarmStalePin). Without it the flag lands whatever the tips are.
//
// The flag is stack-level, so toggling it on any review in the stack governs the
// whole stack. The route's PermWrite middleware requires write access, and
// the caller must also be the review's author or a repo owner.
func (s *Server) handleReviewsAutomerge(w http.ResponseWriter, r *http.Request) {
	if s.automerge == nil {
		writeErr(w, 503, "automerge_disabled", "automerge is not configured on this server")
		return
	}
	var req struct {
		Enabled      bool              `json:"enabled"`
		ExpectedTips map[string]string `json:"expected_tips"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	if !validExpectedTips(w, req.ExpectedTips) {
		return
	}
	if !req.Enabled {
		// Turning it off drops any pin.
		req.ExpectedTips = nil
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	record, err := s.reviews.Review(r.Context(), repoID(repoRec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "load", err)
		return
	}
	rev := &record.Review
	if req.Enabled && refs.IsLaneKey(rev.BranchName) {
		writeErr(w, 409, "lane_automerge", "a contributor's lane never lands by itself: a maintainer lands it")
		return
	}
	if req.Enabled && rev.Origin == "github-pr" {
		// It would land whatever the pull request's author pushes next.
		writeErr(w, 409, "pr_automerge", "a pull request's review never lands by itself: a maintainer merges the pull request")
		return
	}
	// Auto-merge lands the whole stack unattended, so only the people who
	// could abandon it may arm it: the review's author and repo owners.
	if u := ctxUser(r); u == nil || (u.ULID != rev.AuthorULID && !callerOwnsRepo(repoRec, u)) {
		writeErr(w, 403, "not_author_or_owner", "only the review's author or a repo owner can turn auto-merge on or off")
		return
	}
	if req.ExpectedTips != nil {
		// A pin must match the stack as it is now: arming on tips that
		// already moved would only disarm on the next pass.
		stack, err := s.reviews.Stack(r.Context(), repoID(repoRec), rev.BranchName)
		if err != nil {
			writeInternalErr(r.Context(), w, "stack", err)
			return
		}
		if d := automerge.Stale(req.ExpectedTips, openStackTips(stack)); d != nil {
			details := map[string]any{"review_id": d.ReviewID, "tip": d.Tip,
				"required_action": "reload the stack, check what changed, and turn auto-merge on again"}
			msg := fmt.Sprintf("%s was not in expected_tips; its tip is %s", d.ReviewID, shortTip(d.Tip))
			if d.ExpectedTip != "" {
				details["expected_tip"] = d.ExpectedTip
				msg = fmt.Sprintf("%s moved: its tip is %s, not the expected %s", d.ReviewID, shortTip(d.Tip), shortTip(d.ExpectedTip))
			}
			writeErrDetails(w, 409, "stale_tip", msg, details)
			return
		}
	}
	if err := s.automerge.Set(r.Context(), repoRec.Namespace, repoRec.Name, rev.BranchName, req.Enabled, req.ExpectedTips, time.Now()); err != nil {
		writeInternalErr(r.Context(), w, "automerge_set", err)
		return
	}
	// Live update: the payload carries the new value so the action panel
	// applies it directly.
	payload := map[string]any{"review_id": reviewID, "branch": rev.BranchName, "enabled": req.Enabled}
	if req.ExpectedTips != nil {
		payload["expected_tips"] = req.ExpectedTips
	}
	s.publishReviewEventOnBranch(repoRec.RepoID(), rev.BranchName,
		reviewID, "automerge.changed", payload)
	// Enabling on an already-eligible stack should land right away. Fire-and-
	// forget so the response isn't blocked; the evaluator re-checks everything
	// under the repo lock and no-ops when the stack isn't ready.
	if req.Enabled {
		go s.evaluateAutomerge(context.Background(), repoRec.Namespace, repoRec.Name, rev.BranchName)
	}
	resp := map[string]any{"enabled": req.Enabled, "branch": rev.BranchName}
	if req.ExpectedTips != nil {
		resp["expected_tips"] = req.ExpectedTips
	}
	writeJSON(w, 200, resp)
}
