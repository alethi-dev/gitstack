package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

var restoreSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// maxRestoreReviewFloor bounds a restore's review_floor well inside the
// 32-bit range a review number is kept in.
const maxRestoreReviewFloor = 1 << 30

func (s *Server) handleRepoRestoreMain(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	var req struct {
		SHA string `json:"sha"`
		// ReviewFloor is the highest review number the restoring clone's
		// stack names (gs repo restore sends it): the repo's review
		// counter is raised to it, so the stack's push is accepted in a
		// repo made again. Optional; 0 raises nothing.
		ReviewFloor int `json:"review_floor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if !restoreSHARe.MatchString(req.SHA) {
		writeErr(w, 400, "invalid_sha", "sha must be a full 40-character commit SHA")
		return
	}
	if req.ReviewFloor < 0 || req.ReviewFloor > maxRestoreReviewFloor {
		writeErr(w, 400, "invalid_review_floor", fmt.Sprintf("review_floor must be from 0 to %d", maxRestoreReviewFloor))
		return
	}
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}

	// The git side checks the commit and every review, then moves the base
	// branch, under its repo lock.
	rep, err := s.lifecycle.Repair(r.Context(), gitserver.RepairRequest{
		Repo:       repoRec.RepoID(),
		Kind:       gitserver.RepairRestoreBase,
		BaseBranch: repoRec.BaseBranch(),
		SHA:        req.SHA,
		Floor:      req.ReviewFloor,
	})
	var refusal *gitserver.Refusal
	switch {
	case errors.As(err, &refusal) && refusal.Code == "unknown_commit":
		writeErr(w, 400, refusal.Code, refusal.Message)
		return
	case errors.As(err, &refusal):
		writeErr(w, 409, refusal.Code, refusal.Message)
		return
	case err != nil:
		writeInternalErr(r.Context(), w, stepCode(err, "update_main"), stepCause(err))
		return
	}
	if rep.Changed {
		s.auditIfAdmin(r, "repo.restore_main", "repo", repoRec.Namespace+"/"+repoRec.Name, map[string]any{"sha": req.SHA})
	}
	writeJSON(w, 200, map[string]string{
		"old": rep.Before,
		"new": rep.After,
	})
}
