package server

import (
	"time"

	"github.com/alethi-dev/gitstack/ui/views"
)

// Links into the History page from other pages (the review page's landed
// strip, the commit page's "landed via" line).

// historyLandedURL is the History Reviews tab on the (UTC) day a review
// landed, anchored on the review's row so the page opens on it among the
// reviews landed around it. The row's id is its review id; history.js opens
// a collapsed group to show it. base is the branch it landed onto ("" or the
// default branch needs no branch filter); a zero at drops the day filter.
func historyLandedURL(ns, name, base, defaultBranch string, at time.Time, reviewID string) string {
	q := historyBranchQuery(base, defaultBranch)
	if base == "" {
		q.Del("branch")
	}
	if !at.IsZero() {
		u := at.UTC()
		q.Set("day", time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339))
	}
	return historyURL(ns, name, views.HistoryTabReviews, q) + "#" + reviewID
}

// historyStamp is a land time as the History page's stamps show it: "Sep 26
// 11:56" in UTC (history.js rewrites data-history-stamp times in the
// viewer's zone), the full timestamp for the title, and the RFC3339 instant.
func historyStamp(t time.Time) (text, title, at string) {
	if t.IsZero() {
		return "", "", ""
	}
	_, title, at = historyTime(t, time.UTC)
	return t.UTC().Format("Jan 2 15:04"), title, at
}
