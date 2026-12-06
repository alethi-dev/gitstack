package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// maxIntegrationComment caps an integration comment's body.
const maxIntegrationComment = 64 << 10

// registerIntegrationCommentRoutes mounts POST
// /api/v1/repos/{ns}/{name}/reviews/{review_id}/integration_comments
// {"body": "..."}: a review-wide comment by an integration token with the
// comment scope, shown as the integration with a bot label. People
// comment through the review routes.
func (s *Server) registerIntegrationCommentRoutes(r chi.Router) {
	r.With(s.requireIntegrationScope(integrations.ScopeComment)).Post("/reviews/{review_id}/integration_comments", s.handleIntegrationComment)
}

// The comment's author is the integration's id, itself a ULID: review data
// keeps ULID authors, and the review shows a ULID no person has that names
// an integration as that integration (aggregate.Deps.IntegrationLabel).

// requireIntegrationScope admits only an integration token of the repo
// with scope.
func (s *Server) requireIntegrationScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := principalOf(r, ctxRepo(r))
			switch {
			case !ok:
				writeErr(w, 403, "forbidden", "only an integration token may call this")
			case p.Actions != nil && scope == integrations.ScopeChecks:
				// A GitHub Actions run's token: the checks API binds it
				// to the request its run answers.
				next.ServeHTTP(w, r)
			case !p.Token.Has(scope):
				writeErr(w, 403, "token_scope", "this token lacks the "+scope+" scope")
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
}

func (s *Server) handleIntegrationComment(w http.ResponseWriter, r *http.Request) {
	reviewID := chi.URLParam(r, "review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxIntegrationComment+1024)).Decode(&req); err != nil || strings.TrimSpace(req.Body) == "" {
		writeErr(w, 400, "bad_request", `body must be {"body": "<markdown>"}`)
		return
	}
	if len(req.Body) > maxIntegrationComment {
		writeErr(w, 413, "too_large", fmt.Sprintf("a comment is at most %d bytes", maxIntegrationComment))
		return
	}
	rec := ctxRepo(r)
	p, _ := principalOf(r, rec)
	if _, err := s.reviews.Review(r.Context(), repoID(rec), reviewID); errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	} else if err != nil {
		writeInternalErr(r.Context(), w, "review_read", err)
		return
	}
	now := time.Now().UTC()
	raw, err := json.Marshal(map[string]any{"op": "comment_created", "body": req.Body, "anchor": map[string]any{"kind": "change"}})
	if err == nil {
		raw, _, err = ops.ApplyServerOverrides(raw, ops.OverrideArgs{AuthorULID: p.IntegrationID, Now: now})
	}
	var out []byte
	var commentID string
	if err == nil {
		out, commentID, err = ops.ApplyCommentCreatedOverrides(raw)
	}
	if err == nil {
		err = s.appendOps(r.Context(), rec, reviewID, p.IntegrationID, now, "integration comment on "+reviewID, [][]byte{out})
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "comment", err)
		return
	}
	s.RecordAuditAs(r.Context(), p.Actor(), "integration.comment", "review", reviewID, map[string]any{"repo": rec.QualifiedName(), "comment": commentID})
	s.publishReviewEvent(r.Context(), rec.RepoID(), reviewID, "comment.created",
		map[string]any{"review_id": reviewID, "comment_id": commentID})
	writeJSON(w, 201, map[string]any{"review_id": reviewID, "comment_id": commentID})
}

// integrationLabel names integration id for its comments: "Buildkite
// acme/api"; "" when it is gone.
func (s *Server) integrationLabel(ctx context.Context, id string) string {
	if s.integrations == nil {
		return ""
	}
	in, ok, err := s.integrations.Get(ctx, id)
	if err != nil || !ok {
		return ""
	}
	if ci, ok := s.ciConnector(in.Kind); ok {
		return integrationLabel(ci, in)
	}
	return in.Kind
}
