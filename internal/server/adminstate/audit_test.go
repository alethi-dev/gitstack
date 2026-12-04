package adminstate

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestListAudit(t *testing.T) {
	q, _ := seed(t) // seeds users alice (admin) + bob
	ctx := context.Background()

	rows := []db.InsertAdminAuditParams{
		{ID: "01AUD0000000000000000000A", ActorUlid: ulidAlice, Action: "user.set_admin", TargetType: "user", TargetID: "bob", CreatedAt: "2026-06-13T10:00:00Z"},
		{ID: "01AUD0000000000000000000B", ActorUlid: ulidAlice, Action: "repo.delete", TargetType: "repo", TargetID: "acme/api", CreatedAt: "2026-06-13T11:00:00Z"},
		{ID: "01AUD0000000000000000000C", ActorUlid: ulidBob, Action: "repo.visibility", TargetType: "repo", TargetID: "acme/api", CreatedAt: "2026-06-13T12:00:00Z"},
	}
	for _, r := range rows {
		if err := q.InsertAdminAudit(ctx, r); err != nil {
			t.Fatalf("InsertAdminAudit: %v", err)
		}
	}

	all, err := ListAudit(ctx, q, AuditFilter{})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("got %d rows; want 3", len(all))
	}
	// Newest first; actor resolved to handle.
	if all[0].Action != "repo.visibility" || all[0].Actor != "bob" {
		t.Errorf("row[0] = %+v; want newest repo.visibility by bob", all[0])
	}

	byActor, err := ListAudit(ctx, q, AuditFilter{ActorHandle: "alice"})
	if err != nil {
		t.Fatalf("ListAudit actor: %v", err)
	}
	if len(byActor) != 2 {
		t.Errorf("actor=alice rows = %d; want 2", len(byActor))
	}

	byTarget, err := ListAudit(ctx, q, AuditFilter{Target: "acme/api"})
	if err != nil {
		t.Fatalf("ListAudit target: %v", err)
	}
	if len(byTarget) != 2 {
		t.Errorf("target=acme/api rows = %d; want 2", len(byTarget))
	}

	unknown, err := ListAudit(ctx, q, AuditFilter{ActorHandle: "ghost"})
	if err != nil {
		t.Fatalf("ListAudit unknown actor: %v", err)
	}
	if len(unknown) != 0 {
		t.Errorf("unknown actor rows = %d; want 0", len(unknown))
	}
}

// TestAuditWriter: a written row reads back through ListAudit with its
// actor's handle and its args as JSON; a nil writer writes nothing.
func TestAuditWriter(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	mustInsertUser(t, q, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", Email: "alice@x.io", CreatedAt: "2026-06-01T00:00:00Z"})

	w := NewAuditWriter(sqlDB)
	w.now = func() time.Time { return time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC) }
	if err := w.Write(ctx, AuditRecord{
		ActorULID: ulidAlice, Action: "auth.reauth", TargetType: "user", TargetID: ulidAlice,
		Args: map[string]any{"method": "github"},
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := w.Write(ctx, AuditRecord{Action: "auth.server"}); err != nil {
		t.Fatalf("Write with no actor or args: %v", err)
	}
	rows, err := ListAudit(ctx, q, AuditFilter{ActorHandle: "alice"})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("alice's rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.Actor != "alice" || got.Action != "auth.reauth" || got.TargetID != ulidAlice ||
		got.Args != `{"method":"github"}` || got.CreatedAt != "2026-11-08T12:00:00Z" || got.ID == "" {
		t.Errorf("row = %+v", got)
	}

	var none *AuditWriter
	if NewAuditWriter(nil) != nil {
		t.Error("NewAuditWriter(nil) is not nil")
	}
	if err := none.Write(ctx, AuditRecord{Action: "auth.reauth"}); err != nil {
		t.Errorf("nil writer: %v", err)
	}
}

// At and ArgValues decode what AuditWriter stores, and read a value they
// cannot decode as nothing rather than failing.
func TestAuditEntryDecodes(t *testing.T) {
	e := AuditEntry{CreatedAt: "2026-11-29T10:00:00Z", Args: `{"is_admin":true}`}
	if want := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC); !e.At().Equal(want) {
		t.Errorf("At = %v; want %v", e.At(), want)
	}
	if v := e.ArgValues(); v["is_admin"] != true {
		t.Errorf("ArgValues = %v; want is_admin true", v)
	}
	for _, bad := range []AuditEntry{{}, {CreatedAt: "t", Args: "[1]"}, {Args: "not json"}} {
		if !bad.At().IsZero() || bad.ArgValues() != nil {
			t.Errorf("%+v: At = %v, ArgValues = %v; want zero and nil", bad, bad.At(), bad.ArgValues())
		}
	}
}
