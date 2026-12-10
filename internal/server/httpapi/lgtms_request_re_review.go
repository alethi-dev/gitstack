package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

type rerequestReq struct {
	ReviewID  string `json:"review_id"`
	Addressee string `json:"addressee"`
	Message   string `json:"message,omitempty"`
}

func (s *Server) handleRequestReReview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		writeErr(w, 401, "unauthorized", "")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, int64(ops.MaxBodyBytes)+8*1024))
	var req rerequestReq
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

	loaded, err := s.reviews.Review(ctx, repoID(repoRec), req.ReviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "internal_error", err)
		return
	}
	rev := &loaded.Review
	if rev.AuthorULID == "" || rev.AuthorULID != authorULID {
		writeErr(w, 403, ops.ErrCodeNotReviewAuthor,
			"only the review author can request a re-review")
		return
	}

	addressee := req.Addressee
	if addressee != "" {
		if !ulid.Valid(addressee) {
			writeErr(w, 400, "invalid_ulid", "addressee")
			return
		}
		lgtmState, err := s.reviewWrites.LGTMs(ctx, repoID(repoRec), req.ReviewID)
		if err != nil {
			writeInternalErr(r.Context(), w, "internal_error", err)
			return
		}
		// Asking again covers an LGTM a content patchset made outdated (a
		// withdrawal the server wrote), as well as an active one.
		if cur, ok := lgtmState[addressee]; !ok || (cur.Status != "active" && cur.ClientKind != "system") {
			writeErrDetails(w, 400, ops.ErrCodeAddresseeNoActiveLGTM,
				"addressee has no active or outdated lgtm on this review",
				map[string]any{"addressee": addressee})
			return
		}
	}

	opMap := map[string]any{
		"op": "request_re_review",
	}
	if addressee != "" {
		opMap["addressee"] = addressee
	}
	if req.Message != "" {
		opMap["message"] = req.Message
	}
	opJSON, _ := json.Marshal(opMap)

	now := time.Now()
	envBytes, env, err := ops.ApplyServerOverrides(opJSON, ops.OverrideArgs{
		AuthorULID: authorULID, Now: now, Agent: AgentToken(r.Context()),
	})
	if err != nil {
		writeErr(w, 400, envelopeErrCode(err), envelopeErrMessage(err))
		return
	}
	out, err := ops.ApplyRequestReReviewOverrides(envBytes)
	if err != nil {
		writeErr(w, 400, codeForLGTMErr(err), err.Error())
		return
	}

	mutationPhase(ctx, "append")
	if err := s.appendOps(ctx, repoRec, req.ReviewID, authorULID, now, fmt.Sprintf("request_re_review for %s", addressee), [][]byte{out}); err != nil {
		writeAppendErr(r.Context(), w, err)
		return
	}
	mutationDurable(ctx)
	s.publishReviewEventOnBranch(repoRec.RepoID(), rev.BranchName,
		req.ReviewID, "request_re_review.created",
		map[string]any{
			"review_id": req.ReviewID,
			"addressee": addressee,
			"op_id":     env.OpID,
		})
	mutationPhase(ctx, "aggregate")
	writeAggregateResponse(w, r, s, repoRec.Namespace, repoRec.Name, req.ReviewID, 200)
}
