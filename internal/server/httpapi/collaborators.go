package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Collaborator grants are repo_grants rows (registry). Repo admins change
// them directly: a change takes effect on the next request and is audited.

func (s *Server) handleCollabAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ULID string        `json:"ulid"`
		Role registry.Role `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	target, ok := s.users.ByULID(r.Context(), body.ULID)
	if !ok {
		writeErr(w, 400, "unknown_user", body.ULID)
		return
	}
	if !registry.ValidRole(body.Role) {
		writeErr(w, 400, "bad_role", string(body.Role))
		return
	}
	rec := ctxRepo(r)
	if target.ULID == rec.OwnerULID {
		writeErr(w, 400, "repo_owner", "the repo's owner already holds every role")
		return
	}
	if rec.GrantRole(target.ULID) == body.Role {
		writeJSON(w, 200, map[string]string{"status": "no_change"})
		return
	}
	if s.collabQuotaExceeded(r.Context(), rec, body.ULID) {
		// The "private_collaborators" feature key is the wire contract clients
		// route on; only the human-readable message moved to member wording.
		writePlanRequired(w, rec.Namespace, plans.FeaturePrivateCollaborators,
			"This private repo is at your plan's member limit (Free 3, Pro 10). Move to Pro for 10, or email dev@alethi.dev about the Enterprise plan for a larger team.")
		return
	}
	by := ""
	if u := ctxUser(r); u != nil {
		by = u.ULID
	}
	if err := s.repos.SetGrant(r.Context(), rec.Namespace, rec.Name, target.ULID, body.Role, by); err != nil {
		writeInternalErr(r.Context(), w, "set_grant", err)
		return
	}
	s.recordAudit(r.Context(), "repo.grant", "repo", rec.QualifiedName(),
		map[string]any{"user": target.Handle, "role": string(body.Role)})
	writeJSON(w, 200, map[string]string{"status": "granted", "role": string(body.Role)})
}

func (s *Server) handleCollabRemove(w http.ResponseWriter, r *http.Request) {
	ulid := chi.URLParam(r, "ulid")
	if ulid == "" {
		writeErr(w, 400, "bad_request", "ulid required")
		return
	}
	target, ok := s.users.ByULID(r.Context(), ulid)
	if !ok {
		writeErr(w, 400, "unknown_user", ulid)
		return
	}
	rec := ctxRepo(r)
	removed, err := s.repos.RemoveGrant(r.Context(), rec.Namespace, rec.Name, target.ULID)
	if err != nil {
		writeInternalErr(r.Context(), w, "remove_grant", err)
		return
	}
	if !removed {
		writeJSON(w, 200, map[string]string{"status": "no_change"})
		return
	}
	s.recordAudit(r.Context(), "repo.revoke", "repo", rec.QualifiedName(),
		map[string]any{"user": target.Handle})
	writeJSON(w, 200, map[string]string{"status": "removed"})
}
