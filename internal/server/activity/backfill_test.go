package activity

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func totals(events []Event) map[string]Counts {
	out := map[string]Counts{}
	for _, e := range events {
		c := out[e.User]
		c.Pushes += e.Counts.Pushes
		c.Lands += e.Counts.Lands
		c.Approvals += e.Counts.Approvals
		c.Stacks += e.Counts.Stacks
		c.DeepStacks += e.Counts.DeepStacks
		out[e.User] = c
	}
	return out
}

func landedReview(id, author, branch, landID, at string, pushes ...store.Patchset) store.Review {
	return store.Review{ReviewID: id, AuthorULID: author, BranchName: branch, Status: store.StatusLanded, LandID: landID, LandedAt: at, Patchsets: pushes}
}

func TestHistoryEvents(t *testing.T) {
	ps := func(pushID, by, at string) store.Patchset {
		return store.Patchset{BranchPushID: pushID, PushedByULID: by, CreatedAt: at}
	}
	var reviews []store.Review
	// Alice's six-review stack, landed in one operation, pushed in one
	// push and later restacked by the server.
	for i := 1; i <= 6; i++ {
		reviews = append(reviews, landedReview(fmt.Sprintf("R%d", i), "A", "feat", "L1", "2026-10-01T12:00:00Z",
			ps("P1", "A", "2026-10-01T09:00:00Z"),
			ps("server-land-R1", "server", "2026-10-01T12:00:00Z")))
	}
	// Bob's records from before land ids: two reviews landed together from
	// one branch, a third a minute later; one created from the web.
	reviews = append(reviews,
		landedReview("R7", "B", "fix", "", "2026-09-01T12:00:00Z", ps("P2", "B", "2026-09-01T10:00:00Z")),
		landedReview("R8", "B", "fix", "", "2026-09-01T12:00:02Z", ps("P2", "B", "2026-09-01T10:00:00Z"), ps("P3", "B", "2026-09-01T11:00:00Z")),
		landedReview("R9", "B", "fix", "", "2026-09-01T12:01:00Z", ps("web-delta-R9", "B", "2026-09-01T11:30:00Z")),
		store.Review{ReviewID: "R10", AuthorULID: "B", BranchName: "wip", Status: store.StatusOpen,
			Patchsets: []store.Patchset{ps("server-rebase-R10", "server", "2026-09-02T00:00:00Z"), ps("P4", "B", "2026-09-02T01:00:00Z")}},
	)
	approvals := map[string][]projection.Approval{
		"R1": {{Reviewer: "B", CreatedAt: "2026-10-01T11:00:00Z"}, {Reviewer: "B", CreatedAt: "2026-10-01T11:30:00Z"}},
		"R7": {{Reviewer: "A", CreatedAt: "2026-09-01T11:59:00Z"}},
	}
	events := HistoryEvents("REPO", reviews, approvals)
	got := totals(events)
	if want := (Counts{Pushes: 1, Lands: 6, Stacks: 1, DeepStacks: 1, Approvals: 1}); got["A"] != want {
		t.Errorf("alice = %+v, want %+v", got["A"], want)
	}
	// P2, P3, P4: three pushes; R7+R8 one stack, R9 another.
	if want := (Counts{Pushes: 3, Lands: 3, Stacks: 2, Approvals: 2}); got["B"] != want {
		t.Errorf("bob = %+v, want %+v", got["B"], want)
	}
	if _, ok := got["server"]; ok {
		t.Errorf("the server got events: %+v", got["server"])
	}
	for _, e := range events {
		if e.RepoID != "REPO" {
			t.Errorf("event %+v in repo %q", e, e.RepoID)
		}
	}
}

// Rebuild replaces only the days before the cutoff, in the user's current
// zone, and a second run writes the same rows.
func TestRebuildIsIdempotentAndKeepsLiveDays(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "A", "alice", "America/New_York")
	addUser(t, sqlDB, "B", "bob", "")
	ctx := context.Background()
	at := func(s string) time.Time {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	// Live rows: one on the cutoff day (kept), one stale before it (replaced).
	r.RecordPush(ctx, "A", "REPO", at("2026-10-10T15:00:00Z"))
	r.RecordPush(ctx, "A", "OLD", at("2026-10-01T15:00:00Z"))
	events := []Event{
		// 02:00 UTC on the 5th is the 4th in New York.
		{User: "A", RepoID: "REPO", At: at("2026-10-05T02:00:00Z"), Counts: Counts{Pushes: 1}},
		{User: "A", RepoID: "REPO", At: at("2026-10-05T03:00:00Z"), Counts: Counts{Lands: 6, Stacks: 1, DeepStacks: 1}},
		{User: "A", RepoID: "REPO", At: at("2026-10-11T12:00:00Z"), Counts: Counts{Pushes: 5}}, // after the cutoff
		{User: "B", RepoID: "REPO", At: at("2026-10-05T02:00:00Z"), Counts: Counts{Approvals: 1}},
		{User: "ghost", RepoID: "REPO", At: at("2026-10-05T02:00:00Z"), Counts: Counts{Approvals: 1}},
	}
	before := mustDate(t, "2026-10-10")
	want := map[string]Counts{
		"2026-10-04 REPO": {Pushes: 1, Lands: 6, Stacks: 1, DeepStacks: 1},
		"2026-10-10 REPO": {Pushes: 1},
	}
	for run := 1; run <= 2; run++ {
		res, err := r.Rebuild(ctx, []string{"A", "ghost"}, before, events)
		if err != nil {
			t.Fatal(err)
		}
		if res.Users != 1 || res.Rows != 1 {
			t.Errorf("run %d: result %+v, want 1 user, 1 row", run, res)
		}
		got := days(t, r, "A")
		if len(got) != len(want) {
			t.Fatalf("run %d: rows %v, want %v", run, got, want)
		}
		for k, w := range want {
			if got[k] != w {
				t.Errorf("run %d: %s = %+v, want %+v", run, k, got[k], w)
			}
		}
	}
	if got := days(t, r, "B"); len(got) != 0 {
		t.Errorf("bob was not rebuilt but has rows %v", got)
	}
}

// Rebuild replaces the activity counts of the days it owns but keeps their
// commit counts, which belong to the commit index.
func TestRebuildKeepsCommitCounts(t *testing.T) {
	r, sqlDB := newTestRecorder(t)
	addUser(t, sqlDB, "A", "alice", "")
	ctx := context.Background()
	q := db.New(sqlDB)
	for _, row := range []db.AddUserCommitsParams{
		{UserULID: "A", Day: "2026-10-01", RepoID: "REPO", Commits: 4}, // commits only
		{UserULID: "A", Day: "2026-10-02", RepoID: "REPO", Commits: 2}, // commits and a push
	} {
		if err := q.AddUserCommits(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	r.RecordPush(ctx, "A", "REPO", time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))
	r.RecordPush(ctx, "A", "REPO", time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)) // push only
	if _, err := r.Rebuild(ctx, []string{"A"}, mustDate(t, "2026-10-10"), nil); err != nil {
		t.Fatal(err)
	}
	rows, err := r.Days(ctx, "A", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Row{}
	for _, row := range rows {
		got[row.Day] = row
	}
	if len(got) != 2 {
		t.Fatalf("rows %+v, want the two days with commits", rows)
	}
	for day, commits := range map[string]int64{"2026-10-01": 4, "2026-10-02": 2} {
		row := got[day]
		if row.Commits != commits || row.Pushes != 0 {
			t.Errorf("%s = %+v, want %d commits and no pushes", day, row, commits)
		}
	}
}
