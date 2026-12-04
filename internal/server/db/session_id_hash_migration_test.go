package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
)

// TestSessionIDHash runs the session id migration (00009) over rows as a
// build before it wrote them, keyed by the cookie value: each row is
// rewritten to auth.HashToken of its id, so the session the old build
// minted still resolves from the same cookie, and no row holds a cookie
// value. Down deletes the hashed rows, which an older build cannot match.
func TestSessionIDHash(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	if err := db.MigrateDownTo(ctx, sqlDB, 8); err != nil {
		t.Fatalf("down to 00008: %v", err)
	}
	q := db.New(sqlDB)
	exp := time.Now().Add(sessions.TTL)
	// Cookie values as auth.NewToken makes them (base64url), and one with
	// bytes outside ASCII to pin the UTF-8 encoding.
	cookies := map[string]string{
		"u1": "q3Zk0b-8x_TVyQm2eWc1sJ9rLhA4nPdGfE7uKoXiR5Y",
		"u2": "AAAA_____-----zzzz0000",
		"u3": "café-☃",
	}
	for user, cookie := range cookies {
		if err := q.UpsertSession(ctx, db.UpsertSessionParams{
			ID: cookie, UserULID: user, CSRFToken: "csrf-" + user, ExpiresAt: exp.UnixNano(),
		}); err != nil {
			t.Fatalf("insert %s: %v", user, err)
		}
	}

	if err := db.Migrate(ctx, sqlDB); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows, err := q.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]string{}
	for _, r := range rows {
		stored[r.UserULID] = r.ID
	}
	store := sessions.NewStore(sqlDB)
	for user, cookie := range cookies {
		if want := auth.HashToken(cookie); stored[user] != want {
			t.Errorf("%s: stored id %q, want %q", user, stored[user], want)
		}
		got, ok := store.Get(ctx, cookie)
		if !ok || got.UserULID != user || got.CSRFToken != "csrf-"+user {
			t.Errorf("%s: Get(cookie) = %+v, %v; want the session minted before the migration", user, got, ok)
		}
	}
	if len(rows) != len(cookies) {
		t.Errorf("%d rows after the migration, want %d", len(rows), len(cookies))
	}

	if err := db.MigrateDownTo(ctx, sqlDB, 8); err != nil {
		t.Fatalf("down: %v", err)
	}
	if rows, err := q.ListSessions(ctx); err != nil || len(rows) != 0 {
		t.Errorf("sessions after down = %+v, %v; want none", rows, err)
	}
}
