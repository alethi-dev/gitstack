package activity

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func newTestRecorder(t *testing.T) (*Recorder, *sql.DB) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	return New(sqlDB, sqlDB), sqlDB
}

func addUser(t *testing.T, sqlDB *sql.DB, ulid, handle, zone string) {
	t.Helper()
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle, time_zone) VALUES ($1, $2, $3)`, ulid, handle, zone); err != nil {
		t.Fatalf("insert user: %v", err)
	}
}

func days(t *testing.T, r *Recorder, user string) map[string]Counts {
	t.Helper()
	rows, err := r.Days(context.Background(), user, 0)
	if err != nil {
		t.Fatalf("Days: %v", err)
	}
	out := map[string]Counts{}
	for _, row := range rows {
		out[row.Day+" "+row.RepoID] = Counts{
			Pushes: int(row.Pushes), Lands: int(row.Lands), Approvals: int(row.Approvals),
			Stacks: int(row.Stacks), DeepStacks: int(row.DeepStacks),
		}
	}
	return out
}

func TestAddUpsertsIntoTheOwnersLocalDay(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "U1", "alice", "America/New_York")
	ctx := context.Background()
	// 02:30 UTC on the 13th is still the 12th in New York.
	at := time.Date(2026, 10, 13, 2, 30, 0, 0, time.UTC)
	r.RecordPush(ctx, "U1", "REPO", at)
	r.RecordPush(ctx, "U1", "REPO", at.Add(time.Minute))
	r.RecordApprovals(ctx, "U1", "REPO", at, 2)
	r.RecordPush(ctx, "U1", "OTHER", at)
	got := days(t, r, "U1")
	want := map[string]Counts{
		"2026-10-12 REPO":  {Pushes: 2, Approvals: 2},
		"2026-10-12 OTHER": {Pushes: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %+v, want %+v", k, got[k], w)
		}
	}
}

func TestEmptyZoneIsUTC(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "U1", "alice", "")
	r.RecordPush(context.Background(), "U1", "REPO", time.Date(2026, 10, 13, 2, 30, 0, 0, time.UTC))
	if got := days(t, r, "U1"); got["2026-10-13 REPO"].Pushes != 1 {
		t.Fatalf("rows = %v, want one push on 2026-10-13", got)
	}
}

func TestUnknownUserWritesNothing(t *testing.T) {
	r, _ := newTestRecorder(t)
	err := r.Add(context.Background(), "server", "REPO", time.Now(), Counts{Pushes: 1})
	if !errors.Is(err, ErrUnknownUser) {
		t.Fatalf("Add for unknown user = %v, want ErrUnknownUser", err)
	}
	if got := days(t, r, "server"); len(got) != 0 {
		t.Fatalf("rows = %v, want none", got)
	}
}

func TestRecordLandCreditsEachAuthorPerLand(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "A", "alice", "")
	addUser(t, sqlDB, "B", "bob", "")
	ctx := context.Background()
	at := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	r.RecordLand(ctx, "REPO", at, []string{"A", "A", "A", "B", "A", "A", "A"})
	r.RecordLand(ctx, "REPO", at, []string{"B", "B"})
	a := days(t, r, "A")["2026-10-12 REPO"]
	if want := (Counts{Lands: 6, Stacks: 1, DeepStacks: 1}); a != want {
		t.Errorf("alice = %+v, want %+v", a, want)
	}
	b := days(t, r, "B")["2026-10-12 REPO"]
	if want := (Counts{Lands: 3, Stacks: 2}); b != want {
		t.Errorf("bob = %+v, want %+v", b, want)
	}
}

func TestZoneIsCachedUntilTTL(t *testing.T) {
	sqlDB := dbtest.Open(t)
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	r := newRecorder(sqlDB, sqlDB, func() time.Time { return now })
	addUser(t, sqlDB, "U1", "alice", "Asia/Tokyo")
	ctx := context.Background()
	if name, _, _ := r.Zone(ctx, "U1"); name != "Asia/Tokyo" {
		t.Fatalf("Zone = %q", name)
	}
	if _, err := sqlDB.Exec(`UPDATE users SET time_zone = 'Europe/Paris' WHERE ulid = 'U1'`); err != nil {
		t.Fatal(err)
	}
	if name, _, _ := r.Zone(ctx, "U1"); name != "Asia/Tokyo" {
		t.Fatalf("Zone within TTL = %q, want the cached Asia/Tokyo", name)
	}
	now = now.Add(zoneTTL)
	if name, _, _ := r.Zone(ctx, "U1"); name != "Europe/Paris" {
		t.Fatalf("Zone after TTL = %q, want Europe/Paris", name)
	}
}

func TestDeletingTheUserDeletesTheirRows(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "U1", "alice", "")
	r.RecordPush(context.Background(), "U1", "REPO", time.Now())
	if _, err := sqlDB.Exec(`DELETE FROM users WHERE ulid = 'U1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM user_activity_days`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rows after user delete = %d, want 0", n)
	}
}

func TestNilRecorderIsInert(t *testing.T) {
	var r *Recorder
	r.RecordPush(context.Background(), "U1", "REPO", time.Now())
	r.RecordLand(context.Background(), "REPO", time.Now(), []string{"U1"})
	if rows, err := r.Days(context.Background(), "U1", 0); rows != nil || err != nil {
		t.Fatalf("Days = %v, %v", rows, err)
	}
}

func TestDate(t *testing.T) {
	for _, s := range []string{"1970-01-01", "2000-02-29", "2026-10-12", "2031-12-31"} {
		d, ok := ParseDate(s)
		if !ok || d.String() != s {
			t.Errorf("ParseDate(%q) = %v %v, String %q", s, d, ok, d.String())
		}
		tm, _ := time.Parse(time.DateOnly, s)
		if d.Weekday() != tm.Weekday() {
			t.Errorf("%s Weekday = %v, want %v", s, d.Weekday(), tm.Weekday())
		}
		if DateOf(tm) != d {
			t.Errorf("DateOf(%s) = %v, want %v", s, DateOf(tm), d)
		}
	}
	for _, s := range []string{"", "2026-1-12", "2026/10/12", "2026-13-01", "abcd-10-12"} {
		if _, ok := ParseDate(s); ok {
			t.Errorf("ParseDate(%q) ok, want refused", s)
		}
	}
}

// A zone change moves the next event's day at once (the cache follows it)
// and leaves the rows already written where they were.
func TestSetTimeZoneMovesOnlyLaterEvents(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "U1", "alice", "")
	ctx := context.Background()
	at := time.Date(2026, 10, 13, 2, 30, 0, 0, time.UTC)
	r.RecordPush(ctx, "U1", "REPO", at)
	if err := r.SetTimeZone(ctx, "U1", "America/Los_Angeles"); err != nil {
		t.Fatal(err)
	}
	r.RecordPush(ctx, "U1", "REPO", at)
	got := days(t, r, "U1")
	if got["2026-10-13 REPO"].Pushes != 1 || got["2026-10-12 REPO"].Pushes != 1 {
		t.Fatalf("rows = %v, want one push on each of 10-13 (UTC) and 10-12 (LA)", got)
	}
	for _, bad := range []string{"", "Local", "Nowhere/Special"} {
		if err := r.SetTimeZone(ctx, "U1", bad); !errors.Is(err, ErrInvalidZone) {
			t.Errorf("SetTimeZone(%q) = %v, want ErrInvalidZone", bad, err)
		}
	}
	if err := r.SetTimeZone(ctx, "nobody", "UTC"); !errors.Is(err, ErrUnknownUser) {
		t.Errorf("SetTimeZone(unknown user) = %v, want ErrUnknownUser", err)
	}
}

// The chart opens on Activity until the owner picks Commits; the choice
// is stored, cached, and refused when it is neither.
func TestChartMode(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "U1", "alice", "")
	ctx := context.Background()
	if m, err := r.ChartMode(ctx, "U1"); err != nil || m != ModeActivity {
		t.Fatalf("default mode = %q %v, want activity", m, err)
	}
	if err := r.SetChartMode(ctx, "U1", ModeCommits); err != nil {
		t.Fatal(err)
	}
	if m, err := r.ChartMode(ctx, "U1"); err != nil || m != ModeCommits {
		t.Fatalf("mode = %q %v, want commits", m, err)
	}
	if err := r.SetChartMode(ctx, "U1", "weekly"); !errors.Is(err, ErrInvalidMode) {
		t.Errorf("bad mode: %v, want ErrInvalidMode", err)
	}
	if err := r.SetChartMode(ctx, "ghost", ModeCommits); !errors.Is(err, ErrUnknownUser) {
		t.Errorf("unknown user: %v, want ErrUnknownUser", err)
	}
	// A zone change keeps the mode.
	if err := r.SetTimeZone(ctx, "U1", "Europe/Paris"); err != nil {
		t.Fatal(err)
	}
	if m, _ := r.ChartMode(ctx, "U1"); m != ModeCommits {
		t.Errorf("mode after a zone change = %q, want commits", m)
	}
}
