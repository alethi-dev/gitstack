package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// AdminReviewAudit audits one repo's review records. Provider form of
// GET /api/v1/admin/repos/{ns}/{name}/review-audit.
func (s *Server) AdminReviewAudit(ctx context.Context, ns, name string) (*adminstate.ReviewAuditReport, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.ReviewAuditWith(ctx, q, s.reviewAuditor, ns, name)
}

// AdminReviewAuditAll audits every registered repo. Provider form of
// GET /api/v1/admin/review-audit.
func (s *Server) AdminReviewAuditAll(ctx context.Context) (*adminstate.ReviewAuditAllReport, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.ReviewAuditAllWith(ctx, q, s.reviewAuditor)
}

// reviewAuditor audits one repo through the git side (a read; no lock).
func (s *Server) reviewAuditor(ctx context.Context, repo gitserver.RepoID) (*store.AuditReport, error) {
	rep, err := s.lifecycle.Repair(ctx, gitserver.RepairRequest{
		Repo: repo,
		Kind: gitserver.RepairAudit,
	})
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		return nil, adminstate.ErrRepoDirMissing
	}
	if err != nil {
		return nil, err
	}
	return rep.Audit, nil
}

// handleAdminReviewAudit serves GET /api/v1/admin/repos/{ns}/{name}/review-audit,
// the read-only listing of review records the store refuses to load (and
// any foreign refs) in one repo. It is how an operator sees what a repo
// imported before imports validated review records was left holding, since
// every other read path on such a repo fails closed.
func (s *Server) handleAdminReviewAudit(w http.ResponseWriter, r *http.Request) {
	rep, err := s.AdminReviewAudit(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	if err != nil {
		switch {
		case errors.Is(err, errAdminDisabled):
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		case errors.Is(err, adminstate.ErrRepoNotFound):
			writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		default:
			writeInternalErr(r.Context(), w, "admin_review_audit", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// handleAdminReviewAuditAll serves GET /api/v1/admin/review-audit: the same
// audit over every registered repo, listing only repos with findings.
func (s *Server) handleAdminReviewAuditAll(w http.ResponseWriter, r *http.Request) {
	rep, err := s.AdminReviewAuditAll(r.Context())
	if err != nil {
		if errors.Is(err, errAdminDisabled) {
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
			return
		}
		writeInternalErr(r.Context(), w, "admin_review_audit_all", err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// pruneInvalidReviewsRequest is the body of the prune endpoint. DryRun
// reports the plan without deleting anything.
type pruneInvalidReviewsRequest struct {
	DryRun bool `json:"dry_run"`
}

// handleAdminPruneInvalidReviews serves
// POST /api/v1/admin/repos/{ns}/{name}/prune-invalid-reviews: it deletes the
// review records the audit flags, and only those (see
// store.PruneInvalidReviews for what goes with each record and why). The
// write runs in the server process under the repo's write lock, so it
// serializes against pushes, lands, and PR sync exactly like every other
// server-side ref write; gsadmin is a separate process and never takes that
// lock itself, which is why this is an HTTP verb. No in-memory state needs invalidating afterwards: the hook socket
// caches manifest blobs per branch, not meta refs, and the aggregate cache
// is keyed by an ETag that folds in the meta blob SHA, so entries for a
// deleted record are simply never hit again.
func (s *Server) handleAdminPruneInvalidReviews(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	if _, ok := s.repos.Get(r.Context(), ns, name); !ok {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return
	}
	var req pruneInvalidReviewsRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
			return
		}
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		writeErr(w, http.StatusNotFound, "repo_not_found", err.Error())
		return
	}
	repair, err := s.lifecycle.Repair(r.Context(), gitserver.RepairRequest{
		Repo:   s.repoID(r.Context(), ns, name),
		Kind:   gitserver.RepairPruneInvalid,
		DryRun: req.DryRun,
	})
	if err != nil {
		writeInternalErr(r.Context(), w, "prune_invalid_reviews", err)
		return
	}
	rep := repair.Prune
	if repair.Changed {
		ids := make([]string, 0, len(rep.Findings))
		for _, f := range rep.Findings {
			ids = append(ids, f.ReviewID)
		}
		s.recordAudit(r.Context(), "repo.prune_invalid_reviews", "repo", ns+"/"+name, map[string]any{
			"reviews": ids, "refs": len(rep.Refs), "rows": len(rep.Rows),
		})
	}
	body := map[string]any{
		"repo":     ns + "/" + name,
		"dry_run":  rep.DryRun,
		"findings": rep.Findings,
		"refs":     rep.Refs,
		"rows":     rep.Rows,
	}
	// Records deleted that are not git refs; on git each is a meta ref in
	// refs, and the response keeps its shape.
	if len(rep.Records) > 0 {
		body["records"] = rep.Records
	}
	writeJSON(w, http.StatusOK, body)
}

// skipPushRequest is the body of the skip-push endpoint. DryRun reports
// what it would write without writing.
type skipPushRequest struct {
	Branch string `json:"branch"`
	DryRun bool   `json:"dry_run"`
}

// handleAdminSkipPush serves POST /api/v1/admin/repos/{ns}/{name}/skip-push:
// it force-records one branch of a repo whose review data is in Postgres
// and whose catch-up keeps failing (gitserver.RepairSkipPush), under the
// repo lock like every other repair. With dry_run it reports the branch's
// state and the patchsets it would write. A repo served from git, or a
// branch with no manifest, is refused with 409 skip_push_refused.
func (s *Server) handleAdminSkipPush(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, ok := s.repos.Get(r.Context(), ns, name)
	if !ok {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return
	}
	var req skipPushRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Branch == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "body must name a branch")
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		writeErr(w, http.StatusNotFound, "repo_not_found", err.Error())
		return
	}
	repair, err := s.lifecycle.Repair(r.Context(), gitserver.RepairRequest{
		Repo:       s.repoID(r.Context(), ns, name),
		Kind:       gitserver.RepairSkipPush,
		Branch:     req.Branch,
		BaseBranch: rec.BaseBranch(),
		DryRun:     req.DryRun,
	})
	var refusal *gitserver.Refusal
	switch {
	case errors.As(err, &refusal):
		writeErr(w, http.StatusConflict, refusal.Code, refusal.Message)
		return
	case errors.Is(err, store.ErrUnavailable):
		writeErr(w, http.StatusServiceUnavailable, "review_storage_unavailable", store.ErrUnavailable.Error())
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "skip_push", err)
		return
	}
	rep := repair.SkipPush
	if rep.Written {
		ids := make([]string, 0, len(rep.Patchsets))
		for _, p := range rep.Patchsets {
			ids = append(ids, p.ReviewID)
		}
		s.recordAudit(r.Context(), "repo.skip_push", "repo", ns+"/"+name, map[string]any{
			"branch": req.Branch, "manifest": rep.Manifest, "recorded": rep.Recorded, "reviews": ids,
		})
	}
	writeJSON(w, http.StatusOK, struct {
		Repo string `json:"repo"`
		*gitserver.SkipPushReport
	}{Repo: ns + "/" + name, SkipPushReport: rep})
}
