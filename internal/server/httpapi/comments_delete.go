package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func (s *Server) handleCommentDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		writeErr(w, 401, "unauthorized", "")
		return
	}
	cmtID := chi.URLParam(r, "comment_id")
	if !ulid.Valid(cmtID) {
		writeErr(w, 400, "invalid_ulid", "comment_id")
		return
	}
	reviewID := r.URL.Query().Get("review_id")
	if !reviewid.Valid(reviewID) {
		writeErr(w, 400, "bad_request", "review_id required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 400, "invalid_name", err.Error())
		return
	}
	found, err := s.reviewWrites.OwnComment(ctx, repoID(repoRec), reviewID, authorULID, cmtID)
	if errors.Is(err, gitserver.ErrCommentNotFound) {
		writeErr(w, 404, ops.ErrCodeUnknownComment, "comment not found on your ref")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "internal_error", err)
		return
	}
	if found.Author != authorULID {
		writeErr(w, 403, ops.ErrCodeForbidden, "not the comment's author")
		return
	}

	delOp := map[string]any{
		"op":         "comment_deleted",
		"comment_id": cmtID,
	}
	delJSON, _ := json.Marshal(delOp)

	now := time.Now()
	envBytes, env, err := ops.ApplyServerOverrides(delJSON, ops.OverrideArgs{
		AuthorULID: authorULID, Now: now, Agent: AgentToken(r.Context()),
	})
	if err != nil {
		writeErr(w, 400, envelopeErrCode(err), envelopeErrMessage(err))
		return
	}
	out, err := ops.ApplyCommentDeletedOverrides(envBytes)
	if err != nil {
		writeErr(w, 400, codeForCommentErr(err), err.Error())
		return
	}
	mutationPhase(ctx, "append")
	if err := s.appendOps(ctx, repoRec, reviewID, authorULID, now, fmt.Sprintf("delete comment %s", cmtID), [][]byte{out}); err != nil {
		writeAppendErr(r.Context(), w, err)
		return
	}
	mutationDurable(ctx)
	s.publishReviewEvent(ctx, repoID(repoRec),
		reviewID, "comment.deleted",
		map[string]any{"review_id": reviewID, "comment_id": cmtID, "op_id": env.OpID})

	mutationPhase(ctx, "aggregate")
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
}
