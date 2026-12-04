package httpapi

import (
	"context"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A repo's first review number (docs/design/2026-12-01-repo-rename.md,
// decision 5). Old commits, posts and issues link to
// <host>/<ns>/<name>/reviews/R123; once a renamed repo's name is reused,
// R123 there would be an unrelated review. A repo that starts its numbers
// above the old repo's makes such a link a clean not-found instead. It is
// the review counter's raise (RepairRaiseCounters), which only goes up, so
// it needs no schema of its own and applies only to a repo with no
// reviews yet.

// maxFirstReview bounds a first review number.
const maxFirstReview = 1_000_000_000

// firstReviewRange is the refusal of a first review number out of range.
const firstReviewRange = "first_review must be a number from 1 to 1000000000"

func validFirstReview(n int) bool { return n >= 1 && n <= maxFirstReview }

// raiseFirstReview makes n the number rec's next review gets, by raising
// its review counter to n-1. 0 and 1 change nothing.
func (s *Server) raiseFirstReview(ctx context.Context, rec registry.Repo, n int) error {
	if n <= 1 {
		return nil
	}
	_, err := s.lifecycle.Repair(ctx, gitserver.RepairRequest{Repo: rec.RepoID(), Kind: gitserver.RepairRaiseCounters, Floor: n - 1})
	return err
}

// handleRepoFirstReview sets the first review number of a repo that has no
// reviews yet (PATCH {"first_review"}); one with reviews is refused
// repo_has_reviews.
func (s *Server) handleRepoFirstReview(w http.ResponseWriter, r *http.Request, n int) {
	rec := ctxRepo(r)
	if !validFirstReview(n) {
		writeErr(w, 400, "invalid_first_review", firstReviewRange)
		return
	}
	existing, err := s.reviews.ListReviews(r.Context(), repoID(rec), store.Filter{})
	if err != nil {
		writeInternalErr(r.Context(), w, "list_reviews", err)
		return
	}
	if len(existing) > 0 {
		writeErr(w, 409, "repo_has_reviews", "the repo has reviews already; its first review number can be set only before its first review")
		return
	}
	if err := s.raiseFirstReview(r.Context(), *rec, n); err != nil {
		writeInternalErr(r.Context(), w, "first_review", err)
		return
	}
	writeJSON(w, 200, s.repoResponse(r.Context(), rec))
}
