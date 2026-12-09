package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleMePostAsSelf flips the caller's PostAsSelf flag. Enabling requires a
// connected GitHub identity; without one it returns 403 + an auth_url so the UI
// can route the user into the connect flow before retrying.
func (s *Server) handleMePostAsSelf(w http.ResponseWriter, r *http.Request) {
	u := ctxUser(r)
	if u == nil {
		s.deny(w, r)
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "enabled required")
		return
	}
	if req.Enabled && u.GitHubAppAccessToken == "" {
		writeErrDetails(w, http.StatusForbidden, "github_user_auth_required",
			"Connect your GitHub account to post to GitHub as yourself.",
			map[string]any{"auth_url": "/github/app/user/start?next=" + url.QueryEscape("/settings")})
		return
	}
	// The flag alone: a full-row write from the request's copy of the
	// user could undo a change made since it was read (an admin's disable).
	if err := s.users.SetPostAsSelf(r.Context(), u.ULID, req.Enabled); errors.Is(err, users.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "user")
		return
	} else if err != nil {
		writeInternalErr(r.Context(), w, "update_user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"post_as_self": req.Enabled})
}

// handleMeIssueEmail turns the viewer's issue emails on or off: PUT
// /api/v1/me/issue-email {enabled}, the Settings switch. Their
// subscriptions stay as they are.
func (s *Server) handleMeIssueEmail(w http.ResponseWriter, r *http.Request) {
	u := ctxUser(r)
	if u == nil {
		s.deny(w, r)
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "enabled required")
		return
	}
	if s.sqlDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "this server keeps no settings")
		return
	}
	if err := db.New(s.sqlDB).SetUserIssueEmail(r.Context(), db.SetUserIssueEmailParams{IssueEmail: req.Enabled, ULID: u.ULID}); err != nil {
		writeInternalErr(r.Context(), w, "update_user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"issue_email": req.Enabled})
}

// handleMeReviewerScope keeps the scope the viewer last picked in the
// reviewer picker, so it follows them between browsers: PUT
// /api/v1/me/reviewer-scope {scope}, "stack" (the whole stack's
// reviewers) or "review" (one review's). GET /api/v1/me reads it back as
// reviewer_scope.
func (s *Server) handleMeReviewerScope(w http.ResponseWriter, r *http.Request) {
	u := ctxUser(r)
	if u == nil {
		s.deny(w, r)
		return
	}
	var req struct {
		Scope string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.Scope != store.ScopeStack && req.Scope != store.ScopeReview) {
		writeErr(w, http.StatusBadRequest, "bad_request", `scope must be "stack" or "review"`)
		return
	}
	if s.sqlDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "this server keeps no settings")
		return
	}
	if err := db.New(s.sqlDB).SetUserReviewerScope(r.Context(), db.SetUserReviewerScopeParams{ReviewerScope: req.Scope, ULID: u.ULID}); err != nil {
		writeInternalErr(r.Context(), w, "update_user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviewer_scope": req.Scope})
}
