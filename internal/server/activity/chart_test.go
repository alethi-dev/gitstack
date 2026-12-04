package activity

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func mustDate(t testing.TB, s string) Date {
	t.Helper()
	d, ok := ParseDate(s)
	if !ok {
		t.Fatalf("bad date %q", s)
	}
	return d
}

func TestWindow(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 15, 0, 0, 0, time.UTC) // a Monday
	for _, tc := range []struct {
		name                 string
		now                  time.Time
		loc                  *time.Location
		joinedAt             time.Time
		firstCommit          string
		start, today, joined string
	}{
		{
			name: "joined this year: a year back, to a Sunday", now: now, loc: time.UTC,
			joinedAt: time.Date(2026, 5, 22, 9, 0, 0, 0, time.UTC),
			start:    "2025-10-12", today: "2026-10-12", joined: "2026-05-22",
		},
		{
			name: "joined two years ago: back to the join week", now: now, loc: time.UTC,
			joinedAt: time.Date(2024, 8, 15, 0, 0, 0, 0, time.UTC),
			start:    "2024-08-11", today: "2026-10-12", joined: "2024-08-15",
		},
		{
			name: "joined long ago: five years, rounded forward to a Sunday", now: now, loc: time.UTC,
			joinedAt: time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC),
			start:    "2021-10-17", today: "2026-10-12", joined: "2019-01-01",
		},
		{
			name: "the owner's zone decides today and joined", now: time.Date(2026, 10, 13, 2, 0, 0, 0, time.UTC), loc: la,
			joinedAt: time.Date(2026, 5, 22, 3, 0, 0, 0, time.UTC),
			start:    "2025-10-12", today: "2026-10-12", joined: "2026-05-21",
		},
		{
			name: "unknown join date", now: now, loc: time.UTC,
			start: "2025-10-12", today: "2026-10-12", joined: "2025-10-12",
		},
		{
			name: "commits before joining: back to the first commit's week", now: now, loc: time.UTC,
			joinedAt: time.Date(2026, 5, 22, 9, 0, 0, 0, time.UTC), firstCommit: "2023-03-15",
			start: "2023-03-12", today: "2026-10-12", joined: "2026-05-22",
		},
		{
			name: "commits older than five years: the floor holds", now: now, loc: time.UTC,
			joinedAt: time.Date(2026, 5, 22, 9, 0, 0, 0, time.UTC), firstCommit: "2012-01-01",
			start: "2021-10-17", today: "2026-10-12", joined: "2026-05-22",
		},
		{
			name: "a recent first commit changes nothing", now: now, loc: time.UTC,
			joinedAt: time.Date(2026, 5, 22, 9, 0, 0, 0, time.UTC), firstCommit: "2026-09-01",
			start: "2025-10-12", today: "2026-10-12", joined: "2026-05-22",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := NoCommits
			if tc.firstCommit != "" {
				first = mustDate(t, tc.firstCommit)
			}
			start, today, joined := Window(tc.now, tc.loc, tc.joinedAt, first)
			if start.String() != tc.start || today.String() != tc.today || joined.String() != tc.joined {
				t.Fatalf("Window = %s %s %s, want %s %s %s", start, today, joined, tc.start, tc.today, tc.joined)
			}
			if start.Weekday() != time.Sunday {
				t.Fatalf("start %s is a %s", start, start.Weekday())
			}
		})
	}
}

func TestBuildDaysSumsReadableReposOnly(t *testing.T) {
	start, today := mustDate(t, "2026-10-04"), mustDate(t, "2026-10-12")
	rows := []Row{
		{Day: "2026-10-03", RepoID: "PUB", Pushes: 9},               // before the window
		{Day: "2026-10-04", RepoID: "PUB", Pushes: 1, Approvals: 2}, // index 0
		{Day: "2026-10-04", RepoID: "PRIV", Pushes: 5},
		{Day: "2026-10-10", RepoID: "PUB", Lands: 6, Stacks: 1, DeepStacks: 1},
		{Day: "2026-10-10", RepoID: "GONE", Lands: 1},
		{Day: "2026-10-12", RepoID: "PUB", Pushes: 1},
		{Day: "2026-10-12", RepoID: "OTHER", Pushes: 2, Commits: 4},
		{Day: "2026-10-12", RepoID: "PRIV", Commits: 9},
		{Day: "2026-10-13", RepoID: "PUB", Pushes: 7}, // after today
	}
	asked := map[string]int{}
	readable := func(id string) bool {
		asked[id]++
		return id == "PUB" || id == "OTHER"
	}
	got := BuildDays(rows, start, today, readable)
	if len(got) != 9 {
		t.Fatalf("len = %d, want 9 (start through today)", len(got))
	}
	want := map[int]Day{0: {1, 0, 2, 0, 0, 0}, 6: {0, 6, 0, 1, 1, 0}, 8: {3, 0, 0, 0, 0, 4}}
	for i, d := range got {
		if d != want[i] {
			t.Errorf("day %d = %v, want %v", i, d, want[i])
		}
	}
	for id, n := range asked {
		if n != 1 {
			t.Errorf("readable(%s) asked %d times, want once", id, n)
		}
	}
}

func TestFirstCommitDay(t *testing.T) {
	rows := []Row{
		{Day: "2024-01-01", RepoID: "PRIV", Commits: 3}, // unreadable
		{Day: "2024-02-01", RepoID: "PUB", Pushes: 1},   // no commits
		{Day: "2024-03-01", RepoID: "PUB", Commits: 1},
		{Day: "2024-04-01", RepoID: "PUB", Commits: 1},
	}
	readable := func(id string) bool { return id == "PUB" }
	if got := FirstCommitDay(rows, readable); got != mustDate(t, "2024-03-01") {
		t.Errorf("FirstCommitDay = %s, want 2024-03-01", got)
	}
	if got := FirstCommitDay(rows[:2], readable); got != NoCommits {
		t.Errorf("FirstCommitDay with no readable commits = %d, want NoCommits", got)
	}
}

// fiveYears is a chart's worst case: every day of five years active in four
// repos.
func fiveYears(tb testing.TB) (rows []Row, start, today Date) {
	tb.Helper()
	today = mustDate(tb, "2026-10-12")
	start = today - 5*365
	for d := start; d <= today; d++ {
		for r := range 4 {
			rows = append(rows, Row{Day: d.String(), RepoID: fmt.Sprintf("REPO%d", r), Pushes: 3, Lands: 1, Approvals: 2, Stacks: 1, Commits: 4})
		}
	}
	return rows, start, today
}

// BenchmarkBuildDays is the read builder over five years of four repos.
func BenchmarkBuildDays(b *testing.B) {
	rows, start, today := fiveYears(b)
	readable := func(string) bool { return true }
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		BuildDays(rows, start, today, readable)
	}
}

// BenchmarkChartRead is the whole read: the one indexed query over five
// years of four repos (among other users' rows), the first-commit scan and
// the builder.
func BenchmarkChartRead(b *testing.B) {
	ctx := context.Background()
	sqlDB := dbtest.Open(b)
	for _, u := range []string{"U1", "U2"} {
		if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ($1, $2)`, u, u); err != nil {
			b.Fatal(err)
		}
	}
	rows, start, today := fiveYears(b)
	tx, err := sqlDB.Begin()
	if err != nil {
		b.Fatal(err)
	}
	q := db.New(tx)
	for _, u := range []string{"U1", "U2"} {
		for _, r := range rows {
			if err := q.AddUserActivity(ctx, db.AddUserActivityParams{UserULID: u, Day: r.Day, RepoID: r.RepoID, Pushes: r.Pushes, Lands: r.Lands, Approvals: r.Approvals, Stacks: r.Stacks}); err != nil {
				b.Fatal(err)
			}
			if err := q.AddUserCommits(ctx, db.AddUserCommitsParams{UserULID: u, Day: r.Day, RepoID: r.RepoID, Commits: r.Commits}); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	rec := New(sqlDB, sqlDB)
	readable := func(string) bool { return true }
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := rec.Days(ctx, "U1", start)
		if err != nil {
			b.Fatal(err)
		}
		if len(got) != len(rows) {
			b.Fatalf("rows = %d, want %d", len(got), len(rows))
		}
		FirstCommitDay(got, readable)
		BuildDays(got, start, today, readable)
	}
}
