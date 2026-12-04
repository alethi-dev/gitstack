package server

import (
	"context"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// repoLandedMax is how many reviews the repo home's "Recently landed" card
// lists; the History page has the rest.
const repoLandedMax = 5

// repoLanded reads the landed reviews the "Recently landed" card needs:
// the newest repoLandedMax lands onto branch and every review that landed
// onto it today (UTC), as historyLanded returns them, rather than the
// branch's whole history.
func repoLanded(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, branch string, now time.Time) ([]landedEntry, error) {
	y, m, d := now.UTC().Date()
	return listLanded(ctx, reviews, repo, store.Filter{
		Repo: repo.Namespace + "/" + repo.Name, Status: store.StatusLanded, BaseBranch: branch, NoPatchsets: true,
		NewestLanded: repoLandedMax, LandedSince: time.Date(y, m, d, 0, 0, 0, 0, time.UTC),
	})
}

// repoRecentlyLanded is the repo home's "Recently landed" card: the newest
// landed reviews (landed is newest first, as historyLanded returns it) and
// how many landed today, counted in UTC days like the History page's
// server-rendered day headers.
func repoRecentlyLanded(ctx context.Context, ns, name string, landed []landedEntry, people *historyPeople, now time.Time) (rows []views.RepoHomeLanding, today int) {
	day := historyDayKey(now, time.UTC)
	for _, e := range landed {
		if !e.At.IsZero() && historyDayKey(e.At, time.UTC) == day {
			today++
		}
		if len(rows) >= repoLandedMax {
			continue
		}
		row := views.RepoHomeLanding{
			ReviewID: e.Rev.ReviewID,
			Title:    e.Rev.Title,
			URL:      "/" + ns + "/" + name + "/reviews/" + url.PathEscape(e.Rev.ReviewID),
			LandedBy: people.Person(ctx, e.Rev.LandedByULID),
		}
		if !e.At.IsZero() {
			row.When = relativeAgo(e.At.UTC().Format(time.RFC3339))
			_, row.AtTitle, row.At = historyTime(e.At, time.UTC)
		}
		rows = append(rows, row)
	}
	return rows, today
}
