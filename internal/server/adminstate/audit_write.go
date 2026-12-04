package adminstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// AuditRecord is one row of the audit log: who did what to which target.
type AuditRecord struct {
	// ActorULID is the user who acted; "" for the server itself.
	ActorULID string
	// Action names what happened, "<area>.<verb>": "user.set_admin",
	// "cli_login.approve", "auth.reauth".
	Action     string
	TargetType string
	TargetID   string
	// Args are the details, stored as a JSON object; nil stores none.
	Args map[string]any
}

// AuditWriter appends rows to the audit log (admin_audit). It is the one
// writer for every row: the admin mutations the API records, the org and
// billing changes, and the sign-in events (auth.*), so a command with no
// HTTP server (gitstack-server admin login-link) writes rows the same way.
// A nil *AuditWriter writes nothing.
type AuditWriter struct {
	q   *db.Queries
	now func() time.Time
}

// NewAuditWriter writes to the app database w. A nil w gives a nil writer.
func NewAuditWriter(w *sql.DB) *AuditWriter {
	if w == nil {
		return nil
	}
	return &AuditWriter{q: db.New(w), now: time.Now}
}

// Write appends rec. The row's id is a new ULID and its time is now, to the
// second.
func (a *AuditWriter) Write(ctx context.Context, rec AuditRecord) error {
	if a == nil {
		return nil
	}
	id, err := ulid.New()
	if err != nil {
		return fmt.Errorf("audit: mint id: %w", err)
	}
	var args string
	if len(rec.Args) > 0 {
		b, err := json.Marshal(rec.Args)
		if err != nil {
			return fmt.Errorf("audit: encode args: %w", err)
		}
		args = string(b)
	}
	if err := a.q.InsertAdminAudit(ctx, db.InsertAdminAuditParams{
		ID:         id,
		ActorUlid:  rec.ActorULID,
		Action:     rec.Action,
		TargetType: rec.TargetType,
		TargetID:   rec.TargetID,
		Args:       args,
		CreatedAt:  a.now().UTC().Format(time.RFC3339),
	}); err != nil {
		return fmt.Errorf("audit: write %s: %w", rec.Action, err)
	}
	return nil
}
