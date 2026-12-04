package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// handleReviewsGet serves GET /api/v1/repos/{ns}/{name}/reviews/{review_id}.
// Conditional requests are evaluated only after the aggregate has been
// decorated with live exact-tip check state; see writeAggregateResponse.
func (s *Server) handleReviewsGet(w http.ResponseWriter, r *http.Request) {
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
	// Best-effort crash recovery: the git side finishes or discards any
	// pending land journals before serving the aggregate so a half-completed
	// land heals on read.
	if rerr := s.gitStacks().RecoverLands(r.Context(), repoID(repoRec)); rerr != nil {
		if isRequestCanceled(rerr) {
			writeClientClosed(w)
			return
		}
		log.ErrorContext(r.Context(), "reconcile_pending", "err", rerr, "repo", repoRec.QualifiedName())
	}
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
}
