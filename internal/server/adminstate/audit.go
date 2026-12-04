package adminstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// AuditFilter narrows the admin audit listing. Empty fields are unfiltered.
type AuditFilter struct {
	ActorHandle string
	Target      string
	Limit       int
	Offset      int
}

// AuditEntry is one admin-mutation record with the actor resolved to a handle.
type AuditEntry struct {
	ID         string `json:"id"`
	Actor      string `json:"actor"`
	Action     string `json:"action"`
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
	Args       string `json:"args"`
	CreatedAt  string `json:"created_at"`
}

// At is the entry's time, parsed from CreatedAt (RFC 3339, as AuditWriter
// stamps it); the zero time when it does not parse.
func (e AuditEntry) At() time.Time {
	t, err := time.Parse(time.RFC3339, e.CreatedAt)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ArgValues is Args decoded: the JSON object AuditWriter stored, such as
// {"is_admin": true} on a user.patch. nil when the entry has none or they
// do not decode as an object.
func (e AuditEntry) ArgValues() map[string]any {
	if e.Args == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(e.Args), &m); err != nil {
		return nil
	}
	return m
}

const auditDefaultLimit = 50

// ListAudit returns admin-audit rows newest-first, optionally filtered by actor
// handle and/or target id.
func ListAudit(ctx context.Context, q *db.Queries, f AuditFilter) ([]AuditEntry, error) {
	var actorParam sql.NullString
	if f.ActorHandle != "" {
		u, err := q.GetUserByHandle(ctx, f.ActorHandle)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// Unknown actor matches nothing rather than everything.
			return []AuditEntry{}, nil
		case err != nil:
			return nil, fmt.Errorf("resolve actor: %w", err)
		default:
			actorParam = sql.NullString{String: u.ULID, Valid: true}
		}
	}
	var targetParam sql.NullString
	if f.Target != "" {
		targetParam = sql.NullString{String: f.Target, Valid: true}
	}
	limit := f.Limit
	if limit <= 0 {
		limit = auditDefaultLimit
	}

	rows, err := q.ListAdminAudit(ctx, db.ListAdminAuditParams{
		Actor:  actorParam,
		Target: targetParam,
		Lim:    int64(limit),
		Off:    int64(f.Offset),
	})
	if err != nil {
		return nil, fmt.Errorf("list admin audit: %w", err)
	}
	handles, err := handleMap(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]AuditEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, AuditEntry{
			ID:         r.ID,
			Actor:      handleOr(handles, r.ActorUlid),
			Action:     r.Action,
			TargetType: r.TargetType,
			TargetID:   r.TargetID,
			Args:       r.Args,
			CreatedAt:  r.CreatedAt,
		})
	}
	return out, nil
}
