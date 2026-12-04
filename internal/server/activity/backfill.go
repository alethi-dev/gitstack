package activity

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The backfill rebuilds the rollup from git history for the days before
// the live writers began (docs/design/2026-10-12-contribution-chart.md).

// Event is one contribution recovered from history: user's counts in a
// repo at an instant.
type Event struct {
	User   string
	RepoID string
	At     time.Time
	Counts Counts
}

// legacyLandWindow groups the reviews landed before land ids existed: ones
// landed from one branch this close together were one land (as the
// history page groups them).
const legacyLandWindow = 5 * time.Second

// HistoryEvents recovers repoID's contributions from its review records and
// the LGTMs given on them:
//
//   - a push per client push that wrote patchsets (deduped by its branch
//     push id); the server's own patchsets and web-created reviews are not
//     pushes. Pushes of branches with no review left no record.
//   - per land operation, each author's landed reviews, one stack, and a
//     deep stack at DeepStackReviews. A land is its land id, or for older
//     records the reviews landed from one branch within legacyLandWindow.
//   - an approval per lgtm_given op.
func HistoryEvents(repoID string, reviews []store.Review, approvals map[string][]projection.Approval) []Event {
	var out []Event
	type push struct {
		user string
		at   time.Time
	}
	pushes := map[string]push{}
	type landed struct {
		branch, author, landID string
		at                     time.Time
	}
	var lands []landed
	for i := range reviews {
		rev := &reviews[i]
		for _, ps := range rev.Patchsets {
			if ps.PushedByULID == "" || ps.PushedByULID == "server" ||
				strings.HasPrefix(ps.BranchPushID, "server-") || strings.HasPrefix(ps.BranchPushID, "web-") {
				continue
			}
			at, ok := parseTime(ps.CreatedAt)
			if !ok {
				continue
			}
			key := ps.BranchPushID
			if key == "" {
				key = ps.PushedByULID + "@" + ps.CreatedAt
			}
			if p, seen := pushes[key]; !seen || at.Before(p.at) {
				pushes[key] = push{user: ps.PushedByULID, at: at}
			}
		}
		if rev.Status == store.StatusLanded {
			if at, ok := parseTime(rev.LandedAt); ok {
				lands = append(lands, landed{branch: rev.BranchName, author: rev.AuthorULID, landID: rev.LandID, at: at})
			}
		}
		for _, a := range approvals[rev.ReviewID] {
			if at, ok := parseTime(a.CreatedAt); ok && a.Reviewer != "" {
				out = append(out, Event{User: a.Reviewer, RepoID: repoID, At: at, Counts: Counts{Approvals: 1}})
			}
		}
	}
	for _, p := range pushes {
		out = append(out, Event{User: p.user, RepoID: repoID, At: p.at, Counts: Counts{Pushes: 1}})
	}

	// Group the lands: by land id, else by branch and landing time.
	sort.SliceStable(lands, func(i, j int) bool {
		if lands[i].branch != lands[j].branch {
			return lands[i].branch < lands[j].branch
		}
		return lands[i].at.Before(lands[j].at)
	})
	type group struct {
		at      time.Time
		authors []string
	}
	groups := map[string]*group{}
	var order []string
	legacy, prev := "", landed{}
	for i, l := range lands {
		key := "land:" + l.landID
		if l.landID == "" {
			if legacy == "" || l.branch != prev.branch || l.at.Sub(prev.at) > legacyLandWindow {
				legacy = "legacy:" + l.branch + "@" + l.at.Format(time.RFC3339Nano)
			}
			prev = lands[i]
			key = legacy
		}
		g, ok := groups[key]
		if !ok {
			g = &group{at: l.at}
			groups[key] = g
			order = append(order, key)
		}
		g.authors = append(g.authors, l.author)
	}
	for _, key := range order {
		g := groups[key]
		for author, c := range LandCounts(g.authors) {
			out = append(out, Event{User: author, RepoID: repoID, At: g.at, Counts: c})
		}
	}
	return out
}

func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// RebuildResult is what Rebuild wrote.
type RebuildResult struct {
	Users int `json:"users"`
	Rows  int `json:"rows"`
}

// Rebuild replaces each of users' activity counts for days strictly
// before before with the totals of events (commit counts are the commit
// index's and are kept), bucketed in the user's current zone. Days on
// or after the cutoff belong to the live writers and are never touched, so
// running it again with the same cutoff writes the same rows. Each user is
// replaced in one transaction. Events of other users, and users with no
// users row, are skipped.
func (r *Recorder) Rebuild(ctx context.Context, users []string, before Date, events []Event) (RebuildResult, error) {
	var res RebuildResult
	if r == nil {
		return res, nil
	}
	type key struct {
		day    Date
		repoID string
	}
	acc := make(map[string]map[key]Counts, len(users))
	for _, u := range users {
		acc[u] = map[key]Counts{}
	}
	locs := map[string]*time.Location{}
	for _, e := range events {
		rows, ok := acc[e.User]
		if !ok || e.RepoID == "" {
			continue
		}
		loc, ok := locs[e.User]
		if !ok {
			_, l, err := r.Zone(ctx, e.User)
			switch {
			case errors.Is(err, ErrUnknownUser):
				delete(acc, e.User)
				continue
			case err != nil:
				return res, err
			}
			loc, locs[e.User] = l, l
		}
		day := DateOf(e.At.In(loc))
		if day >= before {
			continue
		}
		k := key{day, e.RepoID}
		c := rows[k]
		c.Pushes += e.Counts.Pushes
		c.Lands += e.Counts.Lands
		c.Approvals += e.Counts.Approvals
		c.Stacks += e.Counts.Stacks
		c.DeepStacks += e.Counts.DeepStacks
		rows[k] = c
	}
	for _, u := range users {
		rows, ok := acc[u]
		if !ok {
			continue
		}
		err := db.Tx(ctx, r.writeDB, func(q *db.Queries) error {
			// The commit counts on those days belong to the commit
			// index, so they stay.
			if err := q.DeleteUserActivityBefore(ctx, db.DeleteUserActivityBeforeParams{UserULID: u, Day: before.String()}); err != nil {
				return err
			}
			if err := q.ClearUserActivityBefore(ctx, db.ClearUserActivityBeforeParams{UserULID: u, Day: before.String()}); err != nil {
				return err
			}
			for k, c := range rows {
				if err := q.AddUserActivity(ctx, db.AddUserActivityParams{
					UserULID: u, Day: k.day.String(), RepoID: k.repoID,
					Pushes: int64(c.Pushes), Lands: int64(c.Lands), Approvals: int64(c.Approvals),
					Stacks: int64(c.Stacks), DeepStacks: int64(c.DeepStacks),
				}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		res.Users++
		res.Rows += len(rows)
	}
	return res, nil
}
