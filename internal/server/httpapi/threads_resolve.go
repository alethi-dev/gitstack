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

func (s *Server) handleThreadResolve(w http.ResponseWriter, r *http.Request) {
	s.handleThreadResolutionOp(w, r, "thread_resolved", ops.ApplyThreadResolvedOverrides)
}

func (s *Server) handleThreadUnresolve(w http.ResponseWriter, r *http.Request) {
	s.handleThreadResolutionOp(w, r, "thread_unresolved", ops.ApplyThreadUnresolvedOverrides)
}

func (s *Server) handleThreadResolutionOp(
	w http.ResponseWriter, r *http.Request,
	kind string, applyKindOverrides func([]byte) ([]byte, error),
) {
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
		writeErr(w, 400, ops.ErrCodeInvalidThreadOp,
			"thread_id must reference a top-level comment")
		return
	}

	if !s.laneResolveAllowed(ctx, w, repoRec, ctxUser(r), reviewID) {
		return
	}
	changeAuthor := s.reviewAuthorULID(ctx, repoRec, reviewID)
	if authorULID != target.Author && (changeAuthor == "" || authorULID != changeAuthor) {
		writeErr(w, 403, ops.ErrCodeForbidden, "not the thread author or change author")
		return
	}

	op := map[string]any{
		"op":        kind,
		"thread_id": rootID,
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
	out, err := applyKindOverrides(envBytes)
	if err != nil {
		writeErr(w, 400, ops.ErrCodeInvalidThreadOp, err.Error())
		return
	}

	mutationPhase(ctx, "append")
	if err := s.appendOps(ctx, repoRec, reviewID, authorULID, now, fmt.Sprintf("%s thread %s", kind, rootID), [][]byte{out}); err != nil {
		writeAppendErr(r.Context(), w, err)
		return
	}
	eventName := "thread.resolved"
	if kind == "thread_unresolved" {
		eventName = "thread.unresolved"
	}
	mutationDurable(ctx)
	s.publishReviewEvent(ctx, repoID(repoRec),
		reviewID, eventName,
		map[string]any{"review_id": reviewID, "thread_id": rootID, "op_id": env.OpID})

	mutationPhase(ctx, "aggregate")
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200)
}
