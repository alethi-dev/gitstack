package githubinbound

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// PruneDone deletes the applied deliveries received before the cutoff, in
// batches past the batch size, and keeps newer ones and every pending or
// failed one.
func TestPruneDoneKeepsFailedPendingAndRecent(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	wq := NewWebhookQueue(sqlDB)
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	old, recent := now.Add(-40*24*time.Hour), now.Add(-10*24*time.Hour)
	cutoff := now.Add(-30 * 24 * time.Hour)

	add := func(id string, at time.Time, status string) {
		t.Helper()
		if err := wq.Enqueue(ctx, id, "issues", []byte(`{}`), at.UnixNano()); err != nil {
			t.Fatal(err)
		}
		var rowID int64
		if err := sqlDB.QueryRowContext(ctx, `SELECT id FROM webhook_events WHERE delivery_id = $1`, id).Scan(&rowID); err != nil {
			t.Fatal(err)
		}
		switch status {
		case "done":
			err := wq.MarkDone(ctx, rowID, at.UnixNano())
			if err != nil {
				t.Fatal(err)
			}
		case "failed":
			if err := wq.MarkFailed(ctx, rowID, 1, "boom", at.UnixNano()); err != nil {
				t.Fatal(err)
			}
		}
	}
	oldDone := pruneBatch + pruneBatch/2
	for i := range oldDone {
		add(fmt.Sprintf("old-done-%d", i), old, "done")
	}
	add("old-failed", old, "failed")
	add("old-pending", old, "pending")
	add("recent-done", recent, "done")

	n, err := wq.PruneDone(ctx, cutoff)
	if err != nil || n != int64(oldDone) {
		t.Fatalf("PruneDone = %d, %v; want %d", n, err, oldDone)
	}
	left := map[string]string{}
	rows, err := sqlDB.QueryContext(ctx, `SELECT delivery_id, status FROM webhook_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		left[id] = status
	}
	want := map[string]string{"old-failed": "failed", "old-pending": "pending", "recent-done": "done"}
	if fmt.Sprint(left) != fmt.Sprint(want) {
		t.Fatalf("rows left %v; want %v", left, want)
	}
	if n, err := wq.PruneDone(ctx, cutoff); err != nil || n != 0 {
		t.Fatalf("second PruneDone = %d, %v; want 0", n, err)
	}
}
