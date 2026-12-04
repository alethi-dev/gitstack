package activity

import (
	"math"
	"time"
)

// Day is one chart day's totals: pushes, lands, approvals, stacks, deep
// stacks and commits, in the order the chart island reads them. Commits
// were appended last, so an island that reads the first five still works.
type Day = [6]int

// maxYears bounds how far back a chart reaches.
const maxYears = 5

// NoCommits is the first commit day of an owner with none in view.
const NoCommits = Date(math.MaxInt32)

// Floor is the earliest day a chart for an owner whose zone is loc can
// show at now: today - 5 years. The chart reads its rows from here.
func Floor(now time.Time, loc *time.Location) Date {
	return DateOf(now.In(loc).AddDate(-maxYears, 0, 0))
}

// Window is the chart's span for an owner whose zone is loc, at now: today
// is the owner's local date; start is the Sunday on or before the
// earliest of joined, today - 364 days and firstCommit, but no earlier
// than Floor (rounded forward to a Sunday). joined is the owner's local
// signup date; a zero joined time is read as the earliest day the chart
// shows. firstCommit is the owner's first day with commits in view
// (FirstCommitDay), NoCommits for none: an imported repo's history can
// predate the account.
func Window(now time.Time, loc *time.Location, joined time.Time, firstCommit Date) (start, today, joinedDate Date) {
	local := now.In(loc)
	today = DateOf(local)
	floor := Floor(now, loc)
	base := min(today-364, firstCommit)
	if !joined.IsZero() {
		joinedDate = DateOf(joined.In(loc))
		base = min(base, joinedDate)
	}
	base = max(base, floor)
	start = base - Date(base.Weekday())
	if start < floor {
		start += 7
	}
	if joined.IsZero() {
		joinedDate = start
	}
	return start, today, joinedDate
}

// BuildDays sums rows into one Day per date from start through today,
// keeping only the repos readable allows. readable is asked once per
// distinct repo id. Rows outside the window (a day written in a zone ahead
// of the current one, a malformed day) are skipped.
func BuildDays(rows []Row, start, today Date, readable func(repoID string) bool) []Day {
	if today < start {
		return []Day{}
	}
	out := make([]Day, int(today-start)+1)
	allowed := map[string]bool{}
	for i := range rows {
		row := &rows[i]
		ok, seen := allowed[row.RepoID]
		if !seen {
			ok = readable(row.RepoID)
			allowed[row.RepoID] = ok
		}
		if !ok {
			continue
		}
		d, valid := ParseDate(row.Day)
		if !valid || d < start || d > today {
			continue
		}
		day := &out[d-start]
		day[0] += int(row.Pushes)
		day[1] += int(row.Lands)
		day[2] += int(row.Approvals)
		day[3] += int(row.Stacks)
		day[4] += int(row.DeepStacks)
		day[5] += int(row.Commits)
	}
	return out
}

// FirstCommitDay is the first day of rows (in day order, as Days returns
// them) with commits in a repo readable allows, NoCommits for none.
func FirstCommitDay(rows []Row, readable func(repoID string) bool) Date {
	for i := range rows {
		if rows[i].Commits == 0 || !readable(rows[i].RepoID) {
			continue
		}
		if d, ok := ParseDate(rows[i].Day); ok {
			return d
		}
	}
	return NoCommits
}
