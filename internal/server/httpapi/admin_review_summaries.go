package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The review summary check (docs/design/2026-10-24-storage-performance.md,
// The review data schema): every review's LGTM state and open-thread
// count are kept beside its op log, rewritten by every op append. The
// check folds every op log again and compares; the hourly job rewrites any
// summary that drifted (and logs each as an error, since a drift is a
// bug), and `gsadmin reviews check-summaries` runs it on demand.

// reviewSummaryCheckInterval is the job's pace.
const reviewSummaryCheckInterval = time.Hour

// WithReviewSummaryCheck sets the check (reviewdatanode.Output); nil, with
// no review database wired, turns the job and the endpoint off.
func (s *Server) WithReviewSummaryCheck(check func(ctx context.Context, fix bool) (store.SummaryCheck, error)) {
	s.reviewSummaryCheck = check
}

// StartReviewSummaryCheck runs the check, with fix, every hour.
func (s *Server) StartReviewSummaryCheck(ctx context.Context) {
	if s.reviewSummaryCheck == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:     "review-summary-check",
		Scope:    jobs.Cluster,
		Interval: reviewSummaryCheckInterval,
		Run: func(ctx context.Context) {
			rep, err := s.reviewSummaryCheck(ctx, true)
			if err != nil {
				log.WarnContext(ctx, "review summary check", "err", err)
				return
			}
			for _, d := range rep.Drift {
				log.ErrorContext(ctx, "review summary check: a summary drifted from its op log and was rewritten",
					"repo", d.Repo, "review", d.ReviewID)
			}
		},
	})
}

// reviewSummaryCheckRequest is the body of POST
// /api/v1/admin/review-summaries/check.
type reviewSummaryCheckRequest struct {
	// Fix rewrites every drifted summary from its op log.
	Fix bool `json:"fix"`
}

// handleAdminReviewSummaryCheck serves POST
// /api/v1/admin/review-summaries/check: the check over every repo, its
// report with each repo named.
func (s *Server) handleAdminReviewSummaryCheck(w http.ResponseWriter, r *http.Request) {
	if s.reviewSummaryCheck == nil {
		writeErr(w, http.StatusServiceUnavailable, "review_storage_unavailable", store.ErrUnavailable.Error())
		return
	}
	var req reviewSummaryCheckRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
			return
		}
	}
	rep, err := s.reviewSummaryCheck(r.Context(), req.Fix)
	if errors.Is(err, store.ErrUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "review_storage_unavailable", store.ErrUnavailable.Error())
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "review_summary_check", err)
		return
	}
	if len(rep.Drift) > 0 {
		names := map[string]string{}
		for _, rec := range s.repos.List(r.Context()) {
			names[rec.ID] = rec.QualifiedName()
		}
		for i := range rep.Drift {
			rep.Drift[i].Name = names[rep.Drift[i].Repo]
		}
		if req.Fix {
			s.recordAudit(r.Context(), "review.summaries_fixed", "server", "review-summaries",
				map[string]any{"reviews": len(rep.Drift)})
		}
	}
	writeJSON(w, http.StatusOK, rep)
}
