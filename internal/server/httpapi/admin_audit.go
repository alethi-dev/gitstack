package httpapi

import (
	"context"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
)

// recordAudit appends an admin_audit row for a successful admin mutation.
// Best-effort: a write failure is logged, not surfaced — the mutation has
// already committed and is the source of truth. Call AFTER the mutation
// succeeds, with the actor taken from the request context.
func (s *Server) recordAudit(ctx context.Context, action, targetType, targetID string, args map[string]any) {
	actor, _ := AuthorULID(ctx)
	s.RecordAuditAs(ctx, actor, action, targetType, targetID, args)
}

// RecordAuditAs writes an admin_audit row attributed to an explicit actor.
// The SSR org-management handlers (ui/server) use it: member mutations are
// privileged even when the actor is an org owner rather than a site admin,
// so the audit trail must cover that door too.
func (s *Server) RecordAuditAs(ctx context.Context, actorULID, action, targetType, targetID string, args map[string]any) {
	if err := s.auditWriter().Write(ctx, adminstate.AuditRecord{
		ActorULID: actorULID, Action: action, TargetType: targetType, TargetID: targetID, Args: args,
	}); err != nil {
		log.ErrorContext(ctx, "admin audit write failed", "action", action, "err", err)
	}
}

// auditWriter writes the audit log on the app database; nil (writing
// nothing) on a server with none.
func (s *Server) auditWriter() *adminstate.AuditWriter {
	return adminstate.NewAuditWriter(s.sqlDB)
}

// handleAdminAudit serves GET /api/v1/admin/audit (admin-only, read-only).
func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	q := s.adminQueries()
	if q == nil {
		writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		return
	}
	query := r.URL.Query()
	limit, err := adminQueryInt(query.Get("limit"), 50, 1, 500)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_limit", "limit must be a positive integer")
		return
	}
	offset, err := adminQueryInt(query.Get("offset"), 0, 0, 1<<30)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_offset", "offset must be a non-negative integer")
		return
	}
	entries, err := adminstate.ListAudit(r.Context(), q, adminstate.AuditFilter{
		ActorHandle: query.Get("actor"),
		Target:      query.Get("target"),
		Limit:       limit,
		Offset:      offset,
	})
	if err != nil {
		writeInternalErr(r.Context(), w, "admin_audit", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": entries})
}

// adminRecentAuditMax caps AdminRecentAudit's limit, the same cap the
// JSON listing puts on ?limit=.
const adminRecentAuditMax = 500

// AdminRecentAudit returns the newest limit rows of the audit log, newest
// first, with each actor resolved to a handle: the same rows GET
// /api/v1/admin/audit and `gsadmin audit` list (adminstate.ListAudit),
// for the overview's Admin actions and the Server page's audit log.
// AuditEntry.At and ArgValues give the time and the details decoded. A
// limit below 1 is 1 and one above 500 is 500. Cheap enough per page load:
// one indexed read of the newest rows plus the users table for the
// handles. errAdminDisabled on a server with no app database.
func (s *Server) AdminRecentAudit(ctx context.Context, limit int) ([]adminstate.AuditEntry, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	limit = min(max(limit, 1), adminRecentAuditMax)
	return adminstate.ListAudit(ctx, q, adminstate.AuditFilter{Limit: limit})
}
