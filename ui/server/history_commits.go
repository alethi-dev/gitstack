package server

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/views"
)

// History Commits tab: the branch's commits, newest first, each tied to the
// review that landed it.

// historyCommitsPageSize is how many commits one page of the Commits tab
// shows before "Load more". Commits that landed together are never split.
const historyCommitsPageSize = 50

// historyCommitsScanMax caps how many commits the Commits tab reads from
// the branch. Filters and the per-day strip see only this window; the tab's
// count still reports the whole branch.
const historyCommitsScanMax = 10000

// branchCommit is one commit on the branch.
type branchCommit struct {
	SHA     string
	At      time.Time // committer date: when it reached the branch
	Author  string    // git author name
	Subject string
}

// loadBranchLog reads up to max commits reachable from branch, newest first.
// truncated reports that the branch holds more. An unknown or unborn branch
// yields no commits and no error. The git side resolves branch to a full
// commit id before it reaches git log, so an option-shaped branch name is
// never read as a flag.
func loadBranchLog(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, branch string, max int) (commits []branchCommit, truncated bool, err error) {
	bl, err := hist.BranchLog(ctx, repo, branch, max)
	if err != nil {
		return nil, false, err
	}
	return branchCommits(bl.Commits), bl.More, nil
}

// branchCommits are the git side's log entries as the history lists show
// them.
func branchCommits(entries []gitserver.LogEntry) []branchCommit {
	var out []branchCommit
	for _, e := range entries {
		out = append(out, branchCommit{SHA: e.SHA, At: e.CommitterTime, Author: e.AuthorName, Subject: commitSubjectOrFallback(e.Subject)})
	}
	return out
}

func commitSubjectOrFallback(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(no commit message)"
	}
	return s
}

// commitStatsReader is the part of the git side's history reads
// (gitserver.History) that reads commits' line counts.
type commitStatsReader interface {
	CommitStats(ctx context.Context, repo gitserver.RepoID, shas []string) (map[string]gitserver.LineStats, error)
}

// commitStat is a commit's line counts against its first parent.
type commitStat struct{ Adds, Dels int }

// loadCommitStats reads shas' line counts (full SHAs from git's own
// output). A merge, a commit git reports no stat for, or a failed read is
// absent.
func loadCommitStats(ctx context.Context, hist commitStatsReader, repo gitserver.RepoID, shas []string) map[string]commitStat {
	out := map[string]commitStat{}
	stats, err := hist.CommitStats(ctx, repo, shas)
	if err != nil {
		return out
	}
	for sha, st := range stats {
		out[sha] = commitStat{Adds: st.Added, Dels: st.Deleted}
	}
	return out
}

// historyCommit is a branch commit with the landed review it came from
// (nil when it came from no review).
type historyCommit struct {
	branchCommit
	Landed *landedEntry
}

// joinLanded ties each commit to the landed review whose recorded landed
// commit it is.
func joinLanded(commits []branchCommit, landed []landedEntry) []historyCommit {
	bySHA := make(map[string]*landedEntry, len(landed))
	for i := range landed {
		if sha := landed[i].Rev.LandedCommitSHA; sha != "" {
			bySHA[sha] = &landed[i]
		}
	}
	out := make([]historyCommit, len(commits))
	for i, c := range commits {
		out[i] = historyCommit{branchCommit: c, Landed: bySHA[c.SHA]}
	}
	return out
}

// landKey is the commit's land-group key ("" for a commit from no review).
func (c historyCommit) landKey() string {
	if c.Landed == nil {
		return ""
	}
	return c.Landed.Key
}

// historyCommitsQuery is what the Commits tab lists.
type historyCommitsQuery struct {
	Offset    int // commits already shown
	Filter    func(historyCommit) bool
	PageQuery url.Values
}

// commitRuns splits commits into runs: consecutive commits whose reviews
// landed in one land action, or a single commit.
func commitRuns(cs []historyCommit) [][]historyCommit {
	var out [][]historyCommit
	for _, c := range cs {
		if n := len(out); n > 0 && c.landKey() != "" && out[n-1][0].landKey() == c.landKey() {
			out[n-1] = append(out[n-1], c)
			continue
		}
		out = append(out, []historyCommit{c})
	}
	return out
}

// buildHistoryCommits lays out one page of commits as days.
func buildHistoryCommits(ctx context.Context, hist commitStatsReader, repo gitserver.RepoID, all []historyCommit, q historyCommitsQuery, people *historyPeople, c historyClock) (days []views.HistoryCommitDay, total int, moreURL, buckets string) {
	ns, name := repo.Namespace, repo.Name
	var kept []historyCommit
	var times []time.Time
	for _, hc := range all {
		if q.Filter == nil || q.Filter(hc) {
			kept = append(kept, hc)
			times = append(times, hc.At)
		}
	}
	total = len(kept)
	buckets = historyBuckets(times)
	dayCount := map[string]int{}
	for _, hc := range kept {
		dayCount[historyDayKey(hc.At, c.Loc)]++
	}
	runs := commitRuns(kept)
	// Find the run the offset falls in; an offset inside a run starts there.
	start, seen := 0, 0
	for start < len(runs) && seen+len(runs[start]) <= q.Offset {
		seen += len(runs[start])
		start++
	}
	if start >= len(runs) {
		return nil, total, "", buckets
	}
	end, n := start, 0
	for end < len(runs) && (n == 0 || n+len(runs[end]) <= historyCommitsPageSize) {
		n += len(runs[end])
		end++
	}
	var shas []string
	for _, run := range runs[start:end] {
		for _, hc := range run {
			shas = append(shas, hc.SHA)
		}
	}
	stats := loadCommitStats(ctx, hist, repo, shas)

	prevDay := ""
	if start > 0 {
		prevDay = historyDayKey(runs[start-1][0].At, c.Loc)
	}
	lastKey := ""
	for _, run := range runs[start:end] {
		for i, hc := range run {
			key := historyDayKey(hc.At, c.Loc)
			if len(days) == 0 || key != lastKey {
				lastKey = key
				label, date := historyDayLabels(hc.At, c)
				days = append(days, views.HistoryCommitDay{
					Label: label, Date: date,
					Summary:   pluralCount(dayCount[key], "commit", "commits"),
					Continued: len(days) == 0 && key == prevDay,
				})
			}
			d := &days[len(days)-1]
			d.Rows = append(d.Rows, historyCommitRow(ctx, ns, name, hc, i, len(run), stats, people, c))
		}
	}
	if end < len(runs) {
		next := url.Values{}
		for k, v := range q.PageQuery {
			next[k] = v
		}
		next.Set("offset", strconv.Itoa(seen+n))
		next.Set("fragment", "more")
		moreURL = historyURL(ns, name, views.HistoryTabCommits, next)
	}
	return days, total, moreURL, buckets
}

func historyCommitRow(ctx context.Context, ns, name string, hc historyCommit, i, n int, stats map[string]commitStat, people *historyPeople, c historyClock) views.HistoryCommitRow {
	t, full, at := historyTime(hc.At, c.Loc)
	row := views.HistoryCommitRow{
		SHA:       hc.SHA,
		ShortSHA:  historyShortSHA(hc.SHA),
		CommitURL: "/" + ns + "/" + name + "/commit/" + hc.SHA,
		Subject:   hc.Subject,
		TimeTitle: full,
		At:        at,
		Author:    commitAuthor(ctx, hc, people),
	}
	if st, ok := stats[hc.SHA]; ok {
		row.Adds = "+" + strconv.Itoa(st.Adds)
		row.Dels = "-" + strconv.Itoa(st.Dels)
	}
	if hc.Landed != nil {
		row.ReviewID = hc.Landed.Rev.ReviewID
		row.ReviewURL = "/" + ns + "/" + name + "/reviews/" + url.PathEscape(row.ReviewID)
	}
	switch {
	case n == 1:
		row.Rail = views.HistoryRailSolo
	case i == 0:
		row.Rail = views.HistoryRailTop
	case i == n-1:
		row.Rail = views.HistoryRailBottom
	default:
		row.Rail = views.HistoryRailMiddle
	}
	if i == 0 {
		row.Time = t
	}
	return row
}

// commitAuthor is who wrote the commit: the review's author when it came
// from a review (a squash land commits as the server), else the git author.
func commitAuthor(ctx context.Context, hc historyCommit, people *historyPeople) views.HistoryPerson {
	if hc.Landed != nil {
		if p := people.Author(ctx, hc.Landed.Rev); p.Handle != "" {
			return p
		}
	}
	return views.HistoryPerson{Handle: hc.Author}
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
