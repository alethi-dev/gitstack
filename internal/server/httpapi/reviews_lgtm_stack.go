package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// lgtmStackResp is POST .../lgtm_stack's answer: the review's aggregate,
// as every review mutation answers, plus what the stack LGTM did.
type lgtmStackResp struct {
	*aggregate.Aggregate
	LGTMStack lgtmStackResult `json:"lgtm_stack"`
}

// lgtmStackResult names the reviews the stack LGTM approved and the ones
// it could not, bottom first.
type lgtmStackResult struct {
	Given  []string           `json:"given"`
	Failed []lgtmStackFailure `json:"failed"`
}

// lgtmStackFailure is one review the stack LGTM could not approve, with
// the error a single LGTM on it would have answered.
type lgtmStackFailure struct {
	ReviewID string `json:"review_id"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// handleReviewsLGTMStack serves POST /api/v1/repos/{ns}/{name}/reviews/{id}/lgtm_stack:
// the caller's LGTM on every review of the stack the capability
// stack_lgtm_ids lists, each at its latest patchset, the way a submit
// verdict gives one. Each LGTM is its own append on its own review, so it
// is best effort: the answer lists the reviews it approved and the ones it
// could not. When it approved none it answers with the first failure.
func (s *Server) handleReviewsLGTMStack(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	authorULID, ok := AuthorULID(ctx)
	if !ok {
		writeErr(w, 401, "unauthorized", "")
		return
	}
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

	// The capability is the eligibility rule, so the bar's count and this
	// endpoint never disagree.
	mutationPhase(ctx, "load")
	agg, _, err := aggregate.GetReview(ctx, s.depsForRequest(), repoRec.Namespace, repoRec.Name, reviewID, "", "", authorULID)
	if errors.Is(err, aggregate.ErrUnknownReview) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "load", err)
		return
	}
	ids := agg.Capabilities.StackLGTMIDs
	if len(ids) == 0 {
		writeErr(w, 409, "nothing_to_lgtm", "this stack has no review for you to LGTM")
		return
	}

	mutationPhase(ctx, "append")
	now := time.Now()
	result := lgtmStackResult{Given: []string{}, Failed: []lgtmStackFailure{}}
	var firstErr error
	for _, id := range ids {
		err := s.lgtmLatest(ctx, repoRec, ctxUser(r), authorULID, id, "", now)
		if err == nil {
			result.Given = append(result.Given, id)
			s.analytics.Capture(authorULID, "review_feedback_submitted", map[string]any{
				"ops": 0, "comments": 0, "verdict": "lgtm", "resolves": 0, "stack": true,
			})
			continue
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", id, err)
		}
		var refusal *apiRefusal
		if !errors.As(err, &refusal) {
			log.ErrorContext(ctx, "stack lgtm", "review_id", id, "err", err)
			refusal = &apiRefusal{500, "internal_error", "internal error"}
		}
		result.Failed = append(result.Failed, lgtmStackFailure{ReviewID: id, Code: refusal.code, Message: refusal.msg})
	}
	if len(result.Given) == 0 {
		var refusal *apiRefusal
		if errors.As(firstErr, &refusal) {
			writeErrDetails(w, refusal.status, refusal.code, ids[0]+": "+refusal.msg, refusalDetails(firstErr))
		} else {
			writeInternalErr(r.Context(), w, "lgtm", firstErr)
		}
		return
	}
	// The new approvals can make the stack automerge-eligible, as a submit's
	// can; one evaluation covers them all.
	go s.evaluateAutomerge(context.Background(), repoRec.Namespace, repoRec.Name, agg.BranchName)

	mutationPhase(ctx, "aggregate")
	writeAggregateResponseAs(w, r, s, repoRec.Namespace, repoRec.Name, reviewID, 200, func(a *aggregate.Aggregate) any {
		return lgtmStackResp{Aggregate: a, LGTMStack: result}
	})
}

// lgtmLatest gives authorULID's LGTM on reviewID at its latest patchset
// with what a submit verdict does around it: the owner check, the
// lgtm_given op, the lgtm.given event, and the approval on the contribution
// chart. A non-empty tip is the commit the approver saw: the LGTM is
// refused (lgtm_outdated) unless the latest patchset ends there, and the
// append refuses it the same way if a push replaces that patchset first.
// A refusal is an *apiRefusal; any other error is the server's.
func (s *Server) lgtmLatest(ctx context.Context, repoRec *registry.Repo, caller *users.User, authorULID, reviewID, tip string, now time.Time) error {
	loaded, err := s.reviews.Review(ctx, repoID(repoRec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		return &apiRefusal{404, "unknown_review_id", "no such review"}
	}
	if err != nil {
		return err
	}
	rev := loaded.Review
	if rev.Status != store.StatusOpen {
		return &apiRefusal{409, "not_open", "review is not open"}
	}
	if len(rev.Patchsets) == 0 {
		return &apiRefusal{400, "invalid_lgtm_op", "the review has no patchset to approve yet"}
	}
	latest := rev.Patchsets[len(rev.Patchsets)-1]
	if tip != "" && latest.TipSHA != tip {
		return &apiRefusal{409, codeLGTMOutdated, "the review has a newer patchset than the one approved"}
	}
	if refusal, err := s.agentLGTMRefusal(ctx, repoRec, &rev, caller, authorULID, true, false); err != nil {
		return err
	} else if refusal != nil {
		return refusal
	}
	if refused, err := s.lgtmNeedsOwner(ctx, repoRec, rev, caller, authorULID); err != nil {
		return err
	} else if refused {
		return &apiRefusal{403, codeOwnersApprovalRequired, msgOwnersApprovalRequired}
	}
	out, opID, refusal := lgtmGivenOp(authorULID, latest.Num, now, AgentToken(ctx))
	if refusal != nil {
		return refusal
	}
	if err := s.appendOps(ctx, repoRec, reviewID, authorULID, now, fmt.Sprintf("lgtm_given on review %s", reviewID), [][]byte{out}); err != nil {
		// Answered as the submit endpoint answers a failed append.
		var gitRefusal *gitserver.Refusal
		if refusal := opRefusalOf(err); refusal != nil {
			return refusal
		} else if errors.As(err, &gitRefusal) {
			return &apiRefusal{400, gitRefusal.Code, gitRefusal.Message}
		}
		return err
	}
	mutationDurable(ctx)
	s.activity.RecordApprovals(ctx, authorULID, repoRec.ID, now, 1)
	s.publishReviewEventOnBranch(repoRec.RepoID(), rev.BranchName, reviewID, "lgtm.given",
		map[string]any{"review_id": reviewID, "reviewer": authorULID, "op_id": opID})
	return nil
}
