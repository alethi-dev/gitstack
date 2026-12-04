package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// GET /api/v1/repos/{ns}/{name}/commits/{sha}/checks reads a commit's CI:
// the verdict of the base branch's required checks on it, one row per
// required check, and the other checks reported on it, the way the review
// bar shows a review's tip. Anyone who can read the repo may call it, and
// so may any of the repo's integration tokens, whatever their scopes (a
// token can already fetch the code): cmd/proddeploy reads a main commit's
// checks this way before it deploys.
//
//	{"sha": "...", "state": "success|pending|failure|missing|disabled",
//	 "required": [{"name", "state", "url", "summary"}], "optional": [...]}
//
// A row's state is passing, failing, running or missing.

func (s *Server) handleCommitChecks(w http.ResponseWriter, r *http.Request) {
	sha := chi.URLParam(r, "sha")
	if !store.ValidSHA(sha) {
		writeErr(w, 400, "bad_request", "sha must be a full, lowercase commit id")
		return
	}
	rec := ctxRepo(r)
	found, err := s.commitInRepo(r.Context(), rec, sha)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks", err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_commit", "this repository has no commit "+sha)
		return
	}
	policy, err := s.loadChecksPolicy(r.Context(), rec)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks_policy", err)
		return
	}
	result, reported, err := s.reviewTipChecks(r.Context(), rec, policy, sha)
	if err != nil {
		writeInternalErr(r.Context(), w, "commit_checks", err)
		return
	}
	sum := aggregate.SummarizeChecks(policy, result, reported)
	writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "state": sum.State, "required": sum.Required, "optional": sum.Optional})
}
