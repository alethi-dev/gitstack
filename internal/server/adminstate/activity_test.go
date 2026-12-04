package adminstate

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// seedActivity builds a fixture around a fixed "now" (2026-07-15T12:00:00Z):
//   - alice: created 60d ago, device seen 2h ago  -> active in 1d/7d/30d
//   - bob:   created 10d ago, device seen 3d ago  -> active in 7d/30d, new in 30d
//   - carol: created 2d ago, device never seen    -> new in 7d/30d, never active
//   - dave:  created 90d ago, browser sign-in 1h ago   -> active in 1d/7d/30d
//   - erin:  created 90d ago, passkey used 5d ago      -> active in 7d/30d
//
// plus sync_usage rows for the current and the previous month.
func seedActivity(t *testing.T) (*db.Queries, time.Time) {
	t.Helper()
	ctx := context.Background()
	q := db.New(dbtest.Open(t))
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

	mustInsertUser(t, q, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: ts(60 * 24 * time.Hour)})
	mustInsertUser(t, q, db.InsertUserParams{ULID: ulidBob, Handle: "bob", CreatedAt: ts(10 * 24 * time.Hour)})
	mustInsertUser(t, q, db.InsertUserParams{ULID: "01J000000000000000000000C0", Handle: "carol", CreatedAt: ts(2 * 24 * time.Hour)})

	devices := []db.InsertDeviceParams{
		{ULID: "01J0000000000000000000DEVA", UserULID: ulidAlice, Name: "laptop", TokenHash: "ha", CreatedAt: ts(60 * 24 * time.Hour), LastSeenAt: ts(2 * time.Hour)},
		// A second alice device seen long ago must not double-count her.
		{ULID: "01J0000000000000000000DEVB", UserULID: ulidAlice, Name: "old", TokenHash: "hb", CreatedAt: ts(60 * 24 * time.Hour), LastSeenAt: ts(20 * 24 * time.Hour)},
		{ULID: "01J0000000000000000000DEVC", UserULID: ulidBob, Name: "laptop", TokenHash: "hc", CreatedAt: ts(10 * 24 * time.Hour), LastSeenAt: ts(3 * 24 * time.Hour)},
		{ULID: "01J0000000000000000000DEVD", UserULID: "01J000000000000000000000C0", Name: "laptop", TokenHash: "hd", CreatedAt: ts(2 * 24 * time.Hour)},
	}
	for _, d := range devices {
		if err := q.InsertDevice(ctx, d); err != nil {
			t.Fatalf("InsertDevice %s: %v", d.Name, err)
		}
	}
	// Web sign-ins count as activity: dave signed in a browser an hour ago,
	// erin used her passkey 5 days ago, and both have no device.
	mustInsertUser(t, q, db.InsertUserParams{ULID: "01J000000000000000000000D0", Handle: "dave", CreatedAt: ts(90 * 24 * time.Hour)})
	mustInsertUser(t, q, db.InsertUserParams{ULID: "01J000000000000000000000E0", Handle: "erin", CreatedAt: ts(90 * 24 * time.Hour)})
	if err := q.UpsertSession(ctx, db.UpsertSessionParams{ID: "dave-browser", UserULID: "01J000000000000000000000D0",
		ExpiresAt: now.Add(time.Hour).Unix(), AuthedAt: now.Add(-time.Hour).Unix()}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	if err := q.InsertIdentity(ctx, db.InsertIdentityParams{UserULID: "01J000000000000000000000E0", Method: "passkey",
		Provider: "localhost", Subject: "k1", CreatedAt: ts(90 * 24 * time.Hour), LastUsedAt: ts(5 * 24 * time.Hour)}); err != nil {
		t.Fatalf("InsertIdentity: %v", err)
	}

	usage := []db.AddSyncUsageParams{
		{Namespace: "alice", Month: "2026-07", Kind: "push", Ops: 40},
		{Namespace: "alice", Month: "2026-07", Kind: "mirror", Ops: 10},
		{Namespace: "bob", Month: "2026-07", Kind: "push", Ops: 70},
		{Namespace: "carol", Month: "2026-07", Kind: "push", Ops: 5},
		// Last month's traffic must not leak into the current report.
		{Namespace: "alice", Month: "2026-06", Kind: "push", Ops: 900},
	}
	for _, u := range usage {
		if err := q.AddSyncUsage(ctx, u); err != nil {
			t.Fatalf("AddSyncUsage %s/%s: %v", u.Namespace, u.Month, err)
		}
	}
	return q, now
}

func TestActivity(t *testing.T) {
	q, now := seedActivity(t)
	rep, err := Activity(context.Background(), q, now)
	if err != nil {
		t.Fatalf("Activity: %v", err)
	}
	if rep.ActiveUsers1d != 2 {
		t.Errorf("active 1d = %d; want 2 (alice, dave)", rep.ActiveUsers1d)
	}
	if rep.ActiveUsers7d != 4 {
		t.Errorf("active 7d = %d; want 4 (alice, bob, dave, erin)", rep.ActiveUsers7d)
	}
	if rep.ActiveUsers30d != 4 {
		t.Errorf("active 30d = %d; want 4 (carol's device was never seen)", rep.ActiveUsers30d)
	}
	if rep.NewUsers7d != 1 {
		t.Errorf("new 7d = %d; want 1 (carol)", rep.NewUsers7d)
	}
	if rep.NewUsers30d != 2 {
		t.Errorf("new 30d = %d; want 2 (bob, carol)", rep.NewUsers30d)
	}
	if rep.Month != "2026-07" {
		t.Errorf("month = %q; want 2026-07", rep.Month)
	}
	if rep.MonthOps != 125 {
		t.Errorf("month ops = %d; want 125 (current month only)", rep.MonthOps)
	}
	want := []NamespaceOps{{Namespace: "bob", Ops: 70}, {Namespace: "alice", Ops: 50}, {Namespace: "carol", Ops: 5}}
	if len(rep.TopNamespaces) != len(want) {
		t.Fatalf("top namespaces = %+v; want %+v", rep.TopNamespaces, want)
	}
	for i, w := range want {
		if rep.TopNamespaces[i] != w {
			t.Errorf("top[%d] = %+v; want %+v", i, rep.TopNamespaces[i], w)
		}
	}
}

// TestActivityEmpty pins the zero state: a fresh server reports zeros and an
// empty namespace list, not errors, so the overview can always render.
func TestActivityEmpty(t *testing.T) {
	q := db.New(dbtest.Open(t))
	rep, err := Activity(context.Background(), q, time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Activity: %v", err)
	}
	if rep.ActiveUsers30d != 0 || rep.NewUsers30d != 0 || rep.MonthOps != 0 || len(rep.TopNamespaces) != 0 {
		t.Errorf("empty-server report = %+v; want zeros", rep)
	}
}
