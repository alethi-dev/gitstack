package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Finding dismissals (docs/design/2026-12-05-policy-star-checks.md,
// decision 13): any writer dismisses a finding a builder reported on an
// open review, with a reason; it applies to (review, builder, check, key)
// while the review is open.
//
//	GET  /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/dismissals
//	POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/dismiss    {"builder": "triage-bot", "check": "security", "key": "...", "reason": "..."}
//	POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/undismiss  {"builder": "triage-bot", "check": "security", "key": "..."}
//
// Nothing re-runs the review's policy.star on a dismissal yet: the
// evaluation that reads findings (findings.Fill, findings.ScriptResult)
// comes in a later stack.

// WithFindingDismissals enables the finding dismissals API.
func (s *Server) WithFindingDismissals(st *findings.Store) { s.dismissals = st }

func (s *Server) registerFindingRoutes(r chi.Router) {
	r.With(s.requireAuthPerm(authz.PermRead)).Get("/reviews/{review_id}/findings/dismissals", s.handleFindingDismissals)
	r.With(s.requireAuthPerm(authz.PermWrite)).Post("/reviews/{review_id}/findings/dismiss", s.handleFindingDismiss)
	r.With(s.requireAuthPerm(authz.PermWrite)).Post("/reviews/{review_id}/findings/undismiss", s.handleFindingUndismiss)
}

// dismissalView is one dismissal as the API shows it.
type dismissalView struct {
	Builder  string `json:"builder"`
	Check    string `json:"check"`
	Key      string `json:"key"`
	By       string `json:"by"`
	Agent    bool   `json:"agent,omitempty"`
	Reason   string `json:"reason"`
	Patchset int    `json:"patchset"`
	At       string `json:"at"`
}

// handleOf is the handle of the account with ulid, "" when it is gone.
func (s *Server) handleOf(r *http.Request) func(ulid string) string {
	return func(ulid string) string {
		if s.users == nil {
			return ""
		}
		if u, ok := s.users.ByULID(r.Context(), ulid); ok {
			return u.Handle
		}
		return ""
	}
}

func (s *Server) dismissalView(r *http.Request, d findings.Dismissal, builder string) dismissalView {
	return dismissalView{Builder: builder, Check: d.Check, Key: d.Finding, By: s.handleOf(r)(d.By), Agent: d.Agent, Reason: d.Reason,
		Patchset: d.Patchset, At: d.At.UTC().Format(time.RFC3339)}
}

// findingReview is the review the request names, or false once it has
// answered why not.
func (s *Server) findingReview(w http.ResponseWriter, r *http.Request) (store.Review, bool) {
	if s.dismissals == nil {
		writeErr(w, 503, "unavailable", "finding dismissals are not enabled on this server")
		return store.Review{}, false
	}
	id := chi.URLParam(r, "review_id")
	if !reviewid.Valid(id) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return store.Review{}, false
	}
	rr, err := s.reviews.Review(r.Context(), repoID(ctxRepo(r)), id)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return store.Review{}, false
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "review_read", err)
		return store.Review{}, false
	}
	return rr.Review, true
}

func (s *Server) handleFindingDismissals(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec := ctxRepo(r)
	ds, err := s.dismissals.ForReview(r.Context(), rec.ID, rv.ReviewID)
	if err != nil {
		writeInternalErr(r.Context(), w, "dismissals_read", err)
		return
	}
	names := map[string]string{}
	if s.integrations != nil && len(ds) > 0 {
		builders, err := s.integrations.Builders(r.Context(), rec.ID)
		if err != nil {
			writeInternalErr(r.Context(), w, "builders_read", err)
			return
		}
		for _, b := range builders {
			names[b.ID] = b.Name
		}
	}
	out := make([]dismissalView, 0, len(ds))
	for _, d := range ds {
		out = append(out, s.dismissalView(r, d, names[d.IntegrationID]))
	}
	writeJSON(w, 200, map[string]any{"review_id": rv.ReviewID, "dismissals": out})
}

// dismissBody is the dismiss and undismiss body.
type dismissBody struct {
	Builder string `json:"builder"`
	Check   string `json:"check"`
	Key     string `json:"key"`
	Reason  string `json:"reason"`
}

// dismissKey reads the body and resolves its builder, or answers why not.
func (s *Server) dismissKey(w http.ResponseWriter, r *http.Request, rec *registry.Repo, rv store.Review) (findings.Key, dismissBody, bool) {
	var req dismissBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil ||
		req.Builder == "" || strings.TrimSpace(req.Check) == "" || strings.TrimSpace(req.Key) == "" {
		writeErr(w, 400, "bad_request", `body must be {"builder": "...", "check": "...", "key": "...", "reason": "..."}`)
		return findings.Key{}, req, false
	}
	if rv.Status != store.StatusOpen {
		writeErr(w, 409, "review_closed", "findings are dismissed on open reviews only")
		return findings.Key{}, req, false
	}
	in, err := s.RepoBuilder(r.Context(), rec, req.Builder)
	if errors.Is(err, integrations.ErrNotFound) {
		writeErrDetails(w, 404, "unknown_builder", "this repository has no builder named "+req.Builder, map[string]any{"field": "builder"})
		return findings.Key{}, req, false
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "builders_read", err)
		return findings.Key{}, req, false
	}
	return findings.Key{RepoID: rec.ID, ReviewID: rv.ReviewID, IntegrationID: in.ID, Check: strings.TrimSpace(req.Check),
		Finding: strings.TrimSpace(req.Key)}, req, true
}

func (s *Server) handleFindingDismiss(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	k, req, ok := s.dismissKey(w, r, rec, rv)
	if !ok {
		return
	}
	if len(req.Reason) > findings.MaxReason {
		writeErrDetails(w, 422, "invalid_reason", "a reason is at most 300 bytes", map[string]any{"field": "reason"})
		return
	}
	patchset := 0
	if n := len(rv.Patchsets); n > 0 {
		patchset = rv.Patchsets[n-1].Num
	}
	d, err := s.dismissals.Dismiss(r.Context(), findings.Dismissal{Key: k, By: u.ULID, Agent: AgentToken(r.Context()), Reason: req.Reason, Patchset: patchset})
	if errors.Is(err, findings.ErrNoReason) {
		writeErrDetails(w, 422, "invalid_reason", "a dismissal needs a reason", map[string]any{"field": "reason"})
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "dismiss", err)
		return
	}
	s.RecordAuditAs(r.Context(), u.ULID, "finding.dismiss", "review", rv.ReviewID, map[string]any{"repo": rec.QualifiedName(),
		"builder": req.Builder, "check": k.Check, "key": k.Finding, "agent": d.Agent, "patchset": patchset})
	writeJSON(w, 200, map[string]any{"review_id": rv.ReviewID, "dismissal": s.dismissalView(r, d, req.Builder)})
}

func (s *Server) handleFindingUndismiss(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	k, req, ok := s.dismissKey(w, r, rec, rv)
	if !ok {
		return
	}
	found, err := s.dismissals.Undismiss(r.Context(), k)
	if err != nil {
		writeInternalErr(r.Context(), w, "undismiss", err)
		return
	}
	if !found {
		writeErr(w, 404, "not_dismissed", "this finding is not dismissed")
		return
	}
	s.RecordAuditAs(r.Context(), u.ULID, "finding.undismiss", "review", rv.ReviewID, map[string]any{"repo": rec.QualifiedName(),
		"builder": req.Builder, "check": k.Check, "key": k.Finding, "agent": AgentToken(r.Context())})
	w.WriteHeader(http.StatusNoContent)
}
