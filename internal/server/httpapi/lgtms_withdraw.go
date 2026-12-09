package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

type lgtmWithdrawReq struct {
	ReviewID string `json:"review_id"`
}

func (s *Server) handleLGTMWithdraw(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		writeErr(w, 401, "unauthorized", "")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 8*1024))
	var req lgtmWithdrawReq
	if err := json.Unmarshal(raw, &req); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	if !reviewid.Valid(req.ReviewID) {
		writeErr(w, 400, "bad_request", "review_id required")
		return
	}
	repoRec := ctxRepo(r)
	if err := repo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 400, "invalid_name", err.Error())
		return
	}

	mutationPhase(ctx, "append")
	if err := s.withdrawLGTM(ctx, repoRec, authorULID, req.ReviewID, time.Now()); err != nil {
		var refusal *apiRefusal
		if errors.As(err, &refusal) {
			writeErrDetails(w, refusal.status, refusal.code, refusal.msg, refusalDetails(err))
		} else {
			writeAppendErr(r.Context(), w, err)
		}
		return
	}

	mutationPhase(ctx, "aggregate")
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, req.ReviewID, 200)
}

// withdrawLGTM takes back authorULID's active LGTM on reviewID and tells
// the review's open pages. No active LGTM is an *apiRefusal; a failed
// append is the store's error, for writeAppendErr.
func (s *Server) withdrawLGTM(ctx context.Context, repoRec *registry.Repo, authorULID, reviewID string, now time.Time) error {
	state, err := s.reviewWrites.LGTMs(ctx, repoID(repoRec), reviewID)
	if err != nil {
		return err
	}
	cur, ok := state[authorULID]
	if !ok || cur.Status != "active" {
		return &apiRefusal{400, ops.ErrCodeNoLGTMToWithdraw, "no active lgtm to withdraw on this change"}
	}
	if AgentToken(ctx) && cur.ClientKind != "agent" {
		loaded, err := s.reviews.Review(ctx, repoID(repoRec), reviewID)
		if err != nil {
			return err
		}
		if refusal, err := s.agentLGTMRefusal(ctx, repoRec, &loaded.Review, s.callerByULID(ctx, authorULID), authorULID, false, true); err != nil || refusal != nil {
			if refusal != nil {
				return refusal
			}
			return err
		}
	}

	opJSON, _ := json.Marshal(map[string]any{"op": "lgtm_withdrawn"})
	envBytes, env, err := ops.ApplyServerOverrides(opJSON, ops.OverrideArgs{
		AuthorULID: authorULID, Now: now, Agent: AgentToken(ctx),
	})
	if err != nil {
		return &apiRefusal{400, envelopeErrCode(err), envelopeErrMessage(err)}
	}
	out, err := ops.ApplyLGTMWithdrawnOverrides(envBytes)
	if err != nil {
		return &apiRefusal{400, codeForLGTMErr(err), err.Error()}
	}

	if err := s.appendOps(ctx, repoRec, reviewID, authorULID, now, fmt.Sprintf("lgtm_withdrawn on review %s", reviewID), [][]byte{out}); err != nil {
		return err
	}
	mutationDurable(ctx)
	s.publishReviewEvent(ctx, repoID(repoRec),
		reviewID, "lgtm.withdrawn",
		map[string]any{"review_id": reviewID, "reviewer": authorULID, "op_id": env.OpID})
	return nil
}
