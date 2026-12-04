package server

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/views"
)

// History filters. Every filter lives in the URL so a view is shareable:
//
//	q         title, R-id, SHA prefix, or stack (branch) name
//	by        landed by (handle, or "automerge")      Reviews tab
//	author    author handle
//	approved  approved by (handle)                    Reviews tab
//	range     24h | 7d | 30d | 90d (rolling, so no time zone is involved)
//	day       the RFC3339 start of a day (a bar in the per-day strip): the
//	          24 hours from there. history.js links the viewer's local
//	          midnights; the server's own links (no script) use UTC ones.
//	show      unreviewed: commits from no review      Commits tab
//	path      a repository path: commits that touch it, and the reviews
//	          that landed as those commits (history_path.go)
//	strip     how many historyStripDays windows the per-day strip is paged
//	          back from today (view state, not a filter: it narrows nothing)

// historyStripDays is how many days the per-day bar strip covers.
const historyStripDays = 14

// historyStripMaxPages caps how far back the strip pages (about 20 years).
const historyStripMaxPages = 520

// historyFacetMax caps how many people a facet lists.
const historyFacetMax = 8

var historyRanges = []struct{ key, label string }{
	{"", "Any time"},
	{"24h", "Last 24 hours"},
	{"7d", "Last 7 days"},
	{"30d", "Last 30 days"},
	{"90d", "Last 90 days"},
}

type historyFilter struct {
	Q, By, Author, Approved, Range, Day, Show, Path string
	// Strip is the per-day strip's page: 0 ends on today, 1 the 14 days
	// before that, and so on.
	Strip int
	// pathSHAs is the set of commits on the branch that touch Path, loaded
	// by the handler (withPath); it is data, never part of the URL.
	pathSHAs map[string]bool
	// pendingPath is a `path:` token still being typed at the end of the
	// search box: a live request ignores it, a full page load applies it
	// (settle).
	pendingPath string
}

func parseHistoryFilter(q url.Values) historyFilter {
	f := historyFilter{
		Q:        strings.TrimSpace(q.Get("q")),
		By:       strings.TrimSpace(q.Get("by")),
		Author:   strings.TrimSpace(q.Get("author")),
		Approved: strings.TrimSpace(q.Get("approved")),
	}
	for _, r := range historyRanges {
		if q.Get("range") == r.key {
			f.Range = r.key
		}
	}
	if d := q.Get("day"); d != "" {
		if _, ok := parseHistoryDay(d); ok {
			f.Day = d
		}
	}
	if q.Get("show") == "unreviewed" {
		f.Show = "unreviewed"
	}
	if n, err := strconv.Atoi(q.Get("strip")); err == nil && n > 0 {
		f.Strip = min(n, historyStripMaxPages)
	}
	if p, ok := cleanHistoryPath(q.Get("path")); ok {
		f.Path = p
	}
	// A `path:` token in the search box sets the path filter and leaves the
	// rest as the text query.
	rest, tok, finished := splitPathToken(f.Q)
	f.Q = rest
	if p, ok := cleanHistoryPath(tok); ok {
		if finished {
			f.Path = p
		} else {
			f.pendingPath = p
		}
	}
	return f
}

// settle applies a `path:` token left at the end of the box, unless the
// request is a live keystroke (the viewer may still be typing it).
func (f historyFilter) settle(live bool) historyFilter {
	if !live && f.pendingPath != "" {
		f.Path = f.pendingPath
	}
	f.pendingPath = ""
	return f
}

// forTab drops the filters tab does not have.
func (f historyFilter) forTab(tab string) historyFilter {
	if tab == views.HistoryTabCommits {
		f.By, f.Approved = "", ""
	} else {
		f.Show = ""
	}
	return f
}

func (f historyFilter) active() bool {
	return f.Q != "" || f.By != "" || f.Author != "" || f.Approved != "" ||
		f.Range != "" || f.Day != "" || f.Show != "" || f.Path != ""
}

// query is the URL query for f on top of the branch selection.
func (f historyFilter) query(branchQ url.Values) url.Values {
	out := url.Values{}
	for k, v := range branchQ {
		out[k] = append([]string(nil), v...)
	}
	for k, v := range map[string]string{
		"q": f.Q, "by": f.By, "author": f.Author, "approved": f.Approved,
		"range": f.Range, "day": f.Day, "show": f.Show, "path": f.Path,
	} {
		if v != "" {
			out.Set(k, v)
		}
	}
	if f.Strip > 0 {
		out.Set("strip", strconv.Itoa(f.Strip))
	}
	return out
}

// parseHistoryDay reads a day filter: an RFC3339 instant (the start of the
// viewer's day), or a bare YYYY-MM-DD meaning the UTC day.
func parseHistoryDay(s string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// window is the time span the range or day filter keeps (ok=false: any).
// A day is the 24 hours from its start; a range is a rolling window ending
// now.
func (f historyFilter) window(c historyClock) (from, to time.Time, ok bool) {
	if f.Day != "" {
		if d, ok := parseHistoryDay(f.Day); ok {
			return d, d.Add(24 * time.Hour), true
		}
	}
	far := c.Now.Add(24 * time.Hour) // anything stamped up to now, with slack for clock skew
	switch f.Range {
	case "24h":
		return c.Now.Add(-24 * time.Hour), far, true
	case "7d":
		return c.Now.AddDate(0, 0, -7), far, true
	case "30d":
		return c.Now.AddDate(0, 0, -30), far, true
	case "90d":
		return c.Now.AddDate(0, 0, -90), far, true
	}
	return time.Time{}, time.Time{}, false
}

func (f historyFilter) inWindow(t time.Time, c historyClock) bool {
	from, to, ok := f.window(c)
	return !ok || (!t.Before(from) && t.Before(to))
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return s != ""
}

// historyTextMatch reports whether the search text q (lowercase) matches a
// review id, a SHA prefix, a title/subject, or a stack branch.
func historyTextMatch(q, reviewID, sha, title, branch string) bool {
	if q == "" {
		return true
	}
	id := strings.ToLower(reviewID)
	switch {
	case id != "" && (strings.HasPrefix(id, q) || id == "r"+q):
		return true
	case len(q) >= 4 && isHex(q) && strings.HasPrefix(sha, q):
		return true
	case strings.Contains(strings.ToLower(title), q):
		return true
	case branch != "" && strings.Contains(strings.ToLower(branch), q):
		return true
	}
	return false
}

// reviewMatcher keeps the landed reviews f selects. approved is the set of
// review ids the Approved-by user approved (nil when that filter is off).
func (f historyFilter) reviewMatcher(ctx context.Context, people *historyPeople, approved map[string]bool, c historyClock) func(landedEntry) bool {
	q := strings.ToLower(f.Q)
	return func(e landedEntry) bool {
		r := e.Rev
		if f.By != "" && people.Person(ctx, r.LandedByULID).Handle != f.By {
			return false
		}
		if f.Author != "" && people.Author(ctx, r).Handle != f.Author {
			return false
		}
		if approved != nil && !approved[r.ReviewID] {
			return false
		}
		if f.Path != "" && !f.pathSHAs[r.LandedCommitSHA] {
			return false
		}
		if !f.inWindow(e.At, c) {
			return false
		}
		return historyTextMatch(q, r.ReviewID, r.LandedCommitSHA, r.Title, r.BranchName)
	}
}

// commitMatcher keeps the commits f selects.
func (f historyFilter) commitMatcher(ctx context.Context, people *historyPeople, c historyClock) func(historyCommit) bool {
	q := strings.ToLower(f.Q)
	return func(hc historyCommit) bool {
		if f.Show == "unreviewed" && hc.Landed != nil {
			return false
		}
		if f.Path != "" && !f.pathSHAs[hc.SHA] {
			return false
		}
		if f.Author != "" && commitAuthor(ctx, hc, people).Handle != f.Author {
			return false
		}
		if !f.inWindow(hc.At, c) {
			return false
		}
		id, branch := "", ""
		if hc.Landed != nil {
			id, branch = hc.Landed.Rev.ReviewID, hc.Landed.Rev.BranchName
		}
		return historyTextMatch(q, id, hc.SHA, hc.Subject, branch)
	}
}

// reviewSignalReader is the part of the git side's review reads
// (gitserver.ReviewReads) that reads reviews' approvals and open threads.
type reviewSignalReader interface {
	Signals(ctx context.Context, repo gitserver.RepoID, reviewIDs []string) (map[string]gitserver.ReviewSignals, error)
}

// approvalsBy returns, for each landed review, the ULIDs holding an active
// approval on it.
func approvalsBy(ctx context.Context, reviews reviewSignalReader, repo gitserver.RepoID, es []landedEntry) (map[string][]string, error) {
	ids := make([]string, 0, len(es))
	for _, e := range es {
		ids = append(ids, e.Rev.ReviewID)
	}
	signals, err := reviews.Signals(ctx, repo, ids)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for id, sig := range signals {
		for ulid, l := range sig.LGTMs {
			if l.Status == "active" {
				out[id] = append(out[id], ulid)
			}
		}
	}
	return out, nil
}

// approvedSet is the reviews the user with handle approved.
func approvedSet(ctx context.Context, approvals map[string][]string, people *historyPeople, handle string) map[string]bool {
	out := map[string]bool{}
	for id, ulids := range approvals {
		for _, u := range ulids {
			if people.Person(ctx, u).Handle == handle {
				out[id] = true
			}
		}
	}
	return out
}

// historyView is one History tab's URL state: the tab, its base query
// (branch), and the filters.
type historyView struct {
	ns, name, tab string
	branchQ       url.Values
	f             historyFilter
}

func (v historyView) url(f historyFilter) string {
	return historyURL(v.ns, v.name, v.tab, f.query(v.branchQ))
}

// toggled is f with field set to val, or cleared when it already is val.
func toggled(f historyFilter, field, val string) historyFilter {
	ptr := map[string]*string{
		"by": &f.By, "author": &f.Author, "approved": &f.Approved,
		"day": &f.Day, "show": &f.Show,
	}[field]
	if *ptr == val {
		*ptr = ""
	} else {
		*ptr = val
	}
	if field == "day" {
		f.Range = ""
	}
	return f
}

// facetCount is one person and how many entries they account for.
type facetCount struct {
	person views.HistoryPerson
	n      int
}

// buildFacet lists the most frequent people. Only people with a count are
// listed, except the selected one, which always stays so it can be cleared.
func buildFacet(v historyView, title, field, selected string, counts []facetCount) views.HistoryFacet {
	if selected != "" {
		found := false
		for _, fc := range counts {
			found = found || fc.person.Handle == selected
		}
		if !found {
			counts = append(counts, facetCount{person: views.HistoryPerson{Handle: selected}})
		}
	}
	sort.SliceStable(counts, func(i, j int) bool {
		if counts[i].n != counts[j].n {
			return counts[i].n > counts[j].n
		}
		return counts[i].person.Handle < counts[j].person.Handle
	})
	out := views.HistoryFacet{Title: title}
	for i, fc := range counts {
		if i >= historyFacetMax && fc.person.Handle != selected {
			continue
		}
		out.Items = append(out.Items, views.HistoryFacetItem{
			Person: fc.person,
			Count:  fc.n,
			URL:    v.url(toggled(v.f, field, fc.person.Handle)),
			On:     fc.person.Handle == selected,
		})
	}
	return out
}

// countPeople tallies handles, skipping the unrecorded "-" person.
func countPeople(people []views.HistoryPerson) []facetCount {
	idx := map[string]int{}
	var out []facetCount
	for _, p := range people {
		if p.Handle == "" {
			continue
		}
		if i, ok := idx[p.Handle]; ok {
			out[i].n++
			continue
		}
		idx[p.Handle] = len(out)
		out = append(out, facetCount{person: p, n: 1})
	}
	return out
}

// buildStrip is the per-day bar strip over historyStripDays days, ending
// today or v.f.Strip windows before it, rendered for UTC days; history.js
// redraws it for the viewer's days from side's strip buckets. noun is what
// the bars count ("reviews landed").
func buildStrip(v historyView, times []time.Time, noun string, c historyClock) views.HistorySide {
	now := c.Now.In(c.Loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, c.Loc)
	offset := v.f.Strip * historyStripDays
	last := today.AddDate(0, 0, -offset)
	start := last.AddDate(0, 0, -(historyStripDays - 1))
	counts := make([]int, historyStripDays)
	var recent []time.Time
	older := false
	for _, t := range times {
		// Two spare days either side cover every zone's view of the window.
		if t.After(start.AddDate(0, 0, -2)) && t.Before(last.AddDate(0, 0, 3)) {
			recent = append(recent, t)
		}
		if t.Before(start) {
			older = true
		}
		lt := t.In(c.Loc)
		d := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, c.Loc)
		if i := int(d.Sub(start).Hours()/24 + 0.5); i >= 0 && i < historyStripDays && !d.Before(start) {
			counts[i]++
		}
	}
	peak := 0
	for _, n := range counts {
		peak = max(peak, n)
	}
	selected, hasDay := parseHistoryDay(v.f.Day)
	var bars []views.HistoryBar
	for i, n := range counts {
		day := start.AddDate(0, 0, i)
		h := 4
		if peak > 0 && n > 0 {
			h = max(4, n*56/peak)
		}
		bars = append(bars, views.HistoryBar{
			Count:    n,
			Height:   h,
			Title:    day.Format("Jan 2") + " · " + strconv.Itoa(n) + " " + noun,
			URL:      v.url(toggled(v.f, "day", day.UTC().Format(time.RFC3339))),
			Today:    offset == 0 && i == historyStripDays-1,
			Selected: hasDay && selected.Equal(day),
		})
	}
	base := v.f
	base.Day, base.Range = "", ""
	out := views.HistorySide{
		StripFrom:    start.Format("Jan 2"),
		StripTo:      "Today",
		StripOffset:  offset,
		Bars:         bars,
		StripBuckets: historyBuckets(recent),
		StripURL:     v.url(base),
		StripNoun:    noun,
	}
	if offset > 0 {
		out.StripTo = last.Format("Jan 2")
		newer := v.f
		newer.Strip--
		out.StripNewerURL = v.url(newer)
	}
	if older && v.f.Strip < historyStripMaxPages {
		earlier := v.f
		earlier.Strip++
		out.StripOlderURL = v.url(earlier)
	}
	if hasDay {
		out.StripDay = selected.UTC().Format(time.RFC3339)
	}
	return out
}

// buildFilters is the filter row: the search box, its hidden companions,
// and the chips.
func buildFilters(v historyView, placeholder string) views.HistoryFilters {
	out := views.HistoryFilters{
		Action:      historyURL(v.ns, v.name, v.tab, nil),
		Q:           v.f.Q,
		Placeholder: placeholder,
		ClearURL:    historyURL(v.ns, v.name, v.tab, v.branchQ),
		Active:      v.f.active(),
		DateLabel:   "Any time",
	}
	hidden := v.f
	hidden.Q = ""
	for k, vs := range hidden.query(v.branchQ) {
		for _, val := range vs {
			out.Hidden = append(out.Hidden, views.HistoryHidden{Name: k, Value: val})
		}
	}
	sort.Slice(out.Hidden, func(i, j int) bool { return out.Hidden[i].Name < out.Hidden[j].Name })
	for _, r := range historyRanges {
		f := v.f
		f.Range, f.Day = r.key, ""
		on := v.f.Day == "" && v.f.Range == r.key
		if on {
			out.DateLabel = r.label
		}
		out.DateOptions = append(out.DateOptions, views.HistoryChipOption{Label: r.label, URL: v.url(f), On: on})
	}
	if d, ok := parseHistoryDay(v.f.Day); ok {
		out.DateLabel = d.UTC().Format("Jan 2")
		out.DateAt = d.UTC().Format(time.RFC3339)
	}
	out.DateOn = v.f.Range != "" || v.f.Day != ""
	noPath := v.f
	noPath.Path = ""
	if v.f.Path != "" {
		out.Path = v.f.Path
		out.PathClearURL = v.url(noPath)
	} else {
		// The Path chip's picker: suggestions come from /history/paths,
		// each a link to this view with the path set.
		q := noPath.query(v.branchQ)
		q.Set("tab", v.tab)
		out.PathPickerURL = "/" + v.ns + "/" + v.name + "/history/paths?" + q.Encode()
	}
	if v.tab == views.HistoryTabReviews {
		out.ShowApproved = true
		out.ApprovedLabel = "Approved by"
		if v.f.Approved != "" {
			out.ApprovedLabel = "Approved by " + v.f.Approved
		}
		out.ApprovedOn = v.f.Approved != ""
		out.ApproversURL = "/" + v.ns + "/" + v.name + "/history/approvers"
		if enc := v.f.query(v.branchQ).Encode(); enc != "" {
			out.ApproversURL += "?" + enc
		}
	}
	return out
}
