package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func (s *Server) handleThreadReply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		writeErr(w, 401, "unauthorized", "")
		return
	}
	rootID := chi.URLParam(r, "root_id")
	if !ulid.Valid(rootID) {
		writeErr(w, 400, "invalid_ulid", "root_id")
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
	if !s.discussionAllowed(ctx, w, repoRec, ctxUser(r), true) {
		return
	}

	mutationPhase(ctx, "lookup")
	target, err := s.reviewWrites.Comment(ctx, repoID(repoRec), reviewID, rootID)
	if err != nil {
		if errors.Is(err, gitserver.ErrCommentNotFound) {
			writeErr(w, 404, ops.ErrCodeUnknownThread, "thread root not found")
			return
		}
		writeInternalErr(r.Context(), w, "internal_error", err)
		return
	}
	if target.ParentID != "" {
		writeErr(w, 400, ops.ErrCodeReplyToReply, "thread root is itself a reply (depth-1 only)")
		return
	}

	var body struct {
		Body   string      `json:"body"`
		Anchor *ops.Anchor `json:"anchor,omitempty"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, int64(ops.MaxBodyBytes)+4096))
	if err := json.Unmarshal(raw, &body); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	op := map[string]any{
		"op":        "comment_created",
		"parent_id": rootID,
		"body":      body.Body,
	}
	if body.Anchor != nil {
		op["anchor"] = body.Anchor
	} else {
		op["anchor"] = map[string]any{"kind": "change"}
	}
	opJSON, _ := json.Marshal(op)

	now := time.Now()
	envBytes, env, err := ops.ApplyServerOverrides(opJSON, ops.OverrideArgs{
		AuthorULID: authorULID, Now: now, Agent: AgentToken(r.Context()),
	})
	if err != nil {
		writeErr(w, 400, envelopeErrCode(err), envelopeErrMessage(err))
		return
	}
	out, cmtID, err := ops.ApplyCommentCreatedOverrides(envBytes)
	if err != nil {
		writeErr(w, 400, codeForCommentErr(err), err.Error())
		return
	}

	mutationPhase(ctx, "append")
	if err := s.appendOps(ctx, repoRec, reviewID, authorULID, now, fmt.Sprintf("reply on thread %s", rootID), [][]byte{out}); err != nil {
		writeAppendErr(r.Context(), w, err)
		return
	}
	mutationDurable(ctx)
	s.recordComments(ctx, repoRec, ctxUser(r), 1)
	s.publishReviewEvent(ctx, repoID(repoRec),
		reviewID, "comment.created",
		map[string]any{"review_id": reviewID, "comment_id": cmtID, "op_id": env.OpID})

	mutationPhase(ctx, "aggregate")
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
}
