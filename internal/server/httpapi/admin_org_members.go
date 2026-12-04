package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Admin org-member endpoints back the gsadmin `org members` / `org member`
// verbs. They are site-admin only (requireAdmin), and the acting admin is
// treated as an org owner, so every operation still flows through the
// namespace-package guards: the last owner can never be removed or demoted,
// no matter which surface asks. Adds count seats against the plan's member
// cap, as on the org settings page.

// orgMemberPayload is the JSON shape for one membership row. Handle falls
// back to the raw ULID for deleted users so the row stays addressable.
type orgMemberPayload struct {
	Handle    string `json:"handle"`
	ULID      string `json:"ulid"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at,omitempty"`
}

// resolveAdminOrg loads the {org} URL param. Writes the error response and
// returns ok=false when org members are unavailable or the org is unknown.
func (s *Server) resolveAdminOrg(w http.ResponseWriter, r *http.Request) (org *registry.OrgNamespace, ok bool) {
	if s.orgNamespaces == nil || s.orgMembers == nil {
		writeErr(w, http.StatusServiceUnavailable, "org_members_disabled", "")
		return nil, false
	}
	handle := chi.URLParam(r, "org")
	org, found := s.orgNamespaces.ByHandle(r.Context(), handle)
	if !found {
		writeErr(w, http.StatusNotFound, "org_not_found", "no such org")
		return nil, false
	}
	return org, true
}

// handleAdminOrgMembersList returns an org's membership rows plus its seat
// count (a seat = a distinct member).
func (s *Server) handleAdminOrgMembersList(w http.ResponseWriter, r *http.Request) {
	org, ok := s.resolveAdminOrg(w, r)
	if !ok {
		return
	}
	members := s.orgMembers.ListByOrg(r.Context(), org.Handle)
	rows := make([]orgMemberPayload, 0, len(members))
	for _, m := range members {
		rows = append(rows, orgMemberPayload{
			Handle:    s.orgMemberHandle(r.Context(), m.UserULID),
			ULID:      m.UserULID,
			Role:      m.Role,
			CreatedAt: m.CreatedAt,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Handle < rows[j].Handle })
	writeJSON(w, http.StatusOK, map[string]any{
		"org":        org.Handle,
		"seat_count": len(rows),
		"members":    rows,
	})
}

// handleAdminOrgMemberAdd adds a user (by GitStack handle) to an org.
// Role defaults to member.
func (s *Server) handleAdminOrgMemberAdd(w http.ResponseWriter, r *http.Request) {
	org, ok := s.resolveAdminOrg(w, r)
	if !ok {
		return
	}
	var req struct {
		Handle string `json:"handle"`
		Role   string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Handle == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "handle required")
		return
	}
	if req.Role == "" {
		req.Role = registry.OrgRoleMember
	}
	u, found := s.users.ByHandle(r.Context(), req.Handle)
	if !found {
		writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		return
	}
	// The person added takes a seat like any other member, so the plan's
	// member cap applies here too; raise the org's plan first to go past
	// it. Re-adding a member takes no new seat and falls through to
	// AddOrgMember's already-a-member refusal.
	if _, already := s.orgMembers.Get(r.Context(), org.Handle, u.ULID); !already && s.seatQuotaExceeded(r.Context(), org.Handle) {
		writePlanRequired(w, org.Handle, plans.FeaturePrivateCollaborators,
			"@"+org.Handle+" is at its plan's member limit. Raise its plan before adding members.")
		return
	}
	if err := namespace.AddOrgMember(r.Context(), s.orgMembers, registry.OrgRoleOwner, org.Handle, u.ULID, req.Role); err != nil {
		s.writeOrgMemberErr(r.Context(), w, err)
		return
	}
	s.recordAudit(r.Context(), "org.member.add", "org", org.Handle, map[string]any{"handle": u.Handle, "role": req.Role})
	writeJSON(w, http.StatusOK, s.orgMemberRow(r.Context(), org.Handle, u.ULID))
}

// handleAdminOrgMemberSetRole changes an existing member's role.
func (s *Server) handleAdminOrgMemberSetRole(w http.ResponseWriter, r *http.Request) {
	org, ok := s.resolveAdminOrg(w, r)
	if !ok {
		return
	}
	handle := chi.URLParam(r, "handle")
	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Role == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "role required")
		return
	}
	u, found := s.users.ByHandle(r.Context(), handle)
	if !found {
		writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		return
	}
	if err := namespace.SetOrgMemberRole(r.Context(), s.orgMembers, registry.OrgRoleOwner, org.Handle, u.ULID, req.Role); err != nil {
		s.writeOrgMemberErr(r.Context(), w, err)
		return
	}
	s.recordAudit(r.Context(), "org.member.set_role", "org", org.Handle, map[string]any{"handle": u.Handle, "role": req.Role})
	writeJSON(w, http.StatusOK, s.orgMemberRow(r.Context(), org.Handle, u.ULID))
}

// handleAdminOrgMemberRemove removes a member from an org.
func (s *Server) handleAdminOrgMemberRemove(w http.ResponseWriter, r *http.Request) {
	org, ok := s.resolveAdminOrg(w, r)
	if !ok {
		return
	}
	handle := chi.URLParam(r, "handle")
	u, found := s.users.ByHandle(r.Context(), handle)
	if !found {
		writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		return
	}
	if err := namespace.RemoveOrgMember(r.Context(), s.orgMembers, registry.OrgRoleOwner, org.Handle, u.ULID); err != nil {
		s.writeOrgMemberErr(r.Context(), w, err)
		return
	}
	s.recordAudit(r.Context(), "org.member.remove", "org", org.Handle, map[string]any{"handle": u.Handle})
	w.WriteHeader(http.StatusNoContent)
}

// writeOrgMemberErr maps the namespace-package management errors onto the
// error envelope. The acting site admin passes the owner-role gate by
// construction, so ErrOwnerRoleRequired/ErrNotOrgManager cannot surface here;
// they fall through to a 500 if they ever do.
func (s *Server) writeOrgMemberErr(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, namespace.ErrInvalidOrgRole):
		writeErr(w, http.StatusBadRequest, "bad_role", "role must be one of: owner, admin, member")
	case errors.Is(err, namespace.ErrAlreadyOrgMember):
		writeErr(w, http.StatusConflict, "member_exists", "user is already an org member")
	case errors.Is(err, registry.ErrOrgMemberNotFound):
		writeErr(w, http.StatusNotFound, "member_not_found", "user is not an org member")
	case errors.Is(err, namespace.ErrLastOwner):
		writeErr(w, http.StatusConflict, "last_owner", "an org must keep at least one owner")
	case errors.Is(err, namespace.ErrConcurrentModification):
		writeErr(w, http.StatusConflict, "concurrent_modification", "org membership changed concurrently, retry")
	default:
		writeInternalErr(ctx, w, "org_member_op", err)
	}
}

// orgMemberRow reads back the membership row for a mutation response.
func (s *Server) orgMemberRow(ctx context.Context, orgHandle, userULID string) orgMemberPayload {
	row := orgMemberPayload{Handle: s.orgMemberHandle(ctx, userULID), ULID: userULID}
	if m, ok := s.orgMembers.Get(ctx, orgHandle, userULID); ok {
		row.Role = m.Role
		row.CreatedAt = m.CreatedAt
	}
	return row
}

// orgMemberHandle resolves a member ULID to their handle, falling back to
// the ULID for deleted users.
func (s *Server) orgMemberHandle(ctx context.Context, ulid string) string {
	if u, ok := s.users.ByULID(ctx, ulid); ok {
		return u.Handle
	}
	return ulid
}
