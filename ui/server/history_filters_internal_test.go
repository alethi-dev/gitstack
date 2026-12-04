package server

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestParseHistoryFilterDropsJunk(t *testing.T) {
	t.Parallel()
	f := parseHistoryFilter(url.Values{
		"q": {"  gaps "}, "range": {"forever"}, "day": {"yesterday"}, "show": {"all"}, "by": {"dev"},
	})
	if f.Q != "gaps" || f.Range != "" || f.Day != "" || f.Show != "" || f.By != "dev" {
		t.Fatalf("filter = %+v", f)
	}
	if got := f.forTab(views.HistoryTabCommits); got.By != "" {
		t.Fatalf("commits tab keeps landed-by: %+v", got)
	}
}

func TestHistoryTextMatch(t *testing.T) {
	t.Parallel()
	sha := "8cdd4450aa11223344556677889900aabbccddee"
	for _, tc := range []struct {
		q    string
		want bool
	}{
		{"r88", true},        // R-id prefix
		{"883", true},        // bare number
		{"8cdd", true},       // SHA prefix
		{"8cd", false},       // too short for a SHA, not in the title
		{"popover", true},    // title
		{"new-review", true}, // stack branch
		{"nothing", false},
	} {
		if got := historyTextMatch(tc.q, "R883", sha, "repo home: new popover", "new-review-popover"); got != tc.want {
			t.Errorf("historyTextMatch(%q) = %v, want %v", tc.q, got, tc.want)
		}
	}
}

func TestHistoryReviewMatcherFacetsAndWindow(t *testing.T) {
	t.Parallel()
	c := historyClock{Now: time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC), Loc: time.UTC}
	today := landed("R2", "a", 1, "2026-09-26T10:00:00Z", "L2")
	old := landed("R1", "a", 1, "2026-09-01T10:00:00Z", "L1")
	people := newHistoryPeople(nil)
	keep := func(f historyFilter, e landedEntry) bool {
		return f.reviewMatcher(context.Background(), people, nil, c)(e)
	}
	if !keep(historyFilter{Range: "24h"}, today) || keep(historyFilter{Range: "24h"}, old) {
		t.Fatal("range=24h")
	}
	if !keep(historyFilter{Day: "2026-09-01"}, old) || keep(historyFilter{Day: "2026-09-01"}, today) {
		t.Fatal("day filter (UTC date)")
	}
	// A viewer's local day arrives as the instant of their midnight.
	if !keep(historyFilter{Day: "2026-09-26T04:00:00Z"}, today) || keep(historyFilter{Day: "2026-09-26T11:00:00Z"}, today) {
		t.Fatal("day filter (instant)")
	}
	// Nobody recorded: a landed-by filter keeps nothing.
	if keep(historyFilter{By: "dev"}, today) {
		t.Fatal("landed-by filter kept a review with no lander")
	}
	if keep(historyFilter{}, today) != true {
		t.Fatal("no filter should keep everything")
	}
	approvedOnly := historyFilter{Approved: "x"}
	if approvedOnly.reviewMatcher(context.Background(), people, map[string]bool{"R1": true}, c)(today) {
		t.Fatal("approved filter kept an unapproved review")
	}
}

func TestBuildStripCountsTheLastTwoWeeks(t *testing.T) {
	t.Parallel()
	c := newHistoryClock(time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC))
	v := historyView{ns: "dev", name: "sandbox", tab: views.HistoryTabReviews}
	times := []time.Time{
		time.Date(2026, 9, 26, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 13, 10, 0, 0, 0, time.UTC), // first bar
		time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC), // before the strip, but in the buckets' slack
		time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC),  // long before: not in the buckets
	}
	side := buildStrip(v, times, "reviews landed", c)
	bars := side.Bars
	if len(bars) != 14 || side.StripFrom != "Sep 13" || side.StripNoun != "reviews landed" {
		t.Fatalf("side = %+v", side)
	}
	if bars[13].Count != 2 || !bars[13].Today || bars[13].Height != 56 || bars[0].Count != 1 || bars[5].Height != 4 {
		t.Fatalf("bars = %+v", bars)
	}
	if bars[13].Title != "Sep 26 · 2 reviews landed" || !strings.Contains(bars[13].URL, "day=2026-09-26T00%3A00%3A00Z") {
		t.Fatalf("today bar = %+v", bars[13])
	}
	if side.StripBuckets != historyBuckets(times[:4]) || side.StripURL != "/dev/sandbox/history" {
		t.Fatalf("strip data = %q %q", side.StripBuckets, side.StripURL)
	}
	// The selected day's bar toggles the filter off.
	v.f.Day = "2026-09-26T00:00:00Z"
	side = buildStrip(v, times, "reviews landed", c)
	if !side.Bars[13].Selected || strings.Contains(side.Bars[13].URL, "day=") || side.StripDay != "2026-09-26T00:00:00Z" {
		t.Fatalf("selected bar = %+v day %q", side.Bars[13], side.StripDay)
	}
}

func TestBuildStripPagesBackInTwoWeekWindows(t *testing.T) {
	t.Parallel()
	c := newHistoryClock(time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC))
	v := historyView{ns: "dev", name: "sandbox", tab: views.HistoryTabReviews}
	times := []time.Time{
		time.Date(2026, 9, 26, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC), // last bar one page back
		time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC),  // older still
	}
	side := buildStrip(v, times, "reviews landed", c)
	if side.StripTo != "Today" || side.StripOffset != 0 || side.StripNewerURL != "" ||
		side.StripOlderURL != "/dev/sandbox/history?strip=1" {
		t.Fatalf("page 0 = %+v", side)
	}

	v.f = parseHistoryFilter(url.Values{"strip": {"1"}})
	side = buildStrip(v, times, "reviews landed", c)
	bars := side.Bars
	if side.StripFrom != "Aug 30" || side.StripTo != "Sep 12" || side.StripOffset != 14 {
		t.Fatalf("page 1 labels = %q..%q offset %d", side.StripFrom, side.StripTo, side.StripOffset)
	}
	if bars[13].Count != 1 || bars[13].Today {
		t.Fatalf("page 1 last bar = %+v", bars[13])
	}
	// A bar keeps the page, so picking a day doesn't jump back to today.
	if !strings.Contains(bars[13].URL, "strip=1") || !strings.Contains(side.StripURL, "strip=1") {
		t.Fatalf("page 1 urls = %q %q", bars[13].URL, side.StripURL)
	}
	if side.StripNewerURL != "/dev/sandbox/history" || side.StripOlderURL != "/dev/sandbox/history?strip=2" {
		t.Fatalf("page 1 pager = %q %q", side.StripNewerURL, side.StripOlderURL)
	}
	// Nothing before the window: no older page.
	v.f.Strip = 4
	if side = buildStrip(v, times, "reviews landed", c); side.StripOlderURL != "" {
		t.Fatalf("page 4 older = %q", side.StripOlderURL)
	}
	// Paging is view state, not a filter.
	if v.f.active() {
		t.Fatal("strip counted as an active filter")
	}
	for in, want := range map[string]int{"": 0, "-3": 0, "x": 0, "2": 2, "99999": historyStripMaxPages} {
		if got := parseHistoryFilter(url.Values{"strip": {in}}).Strip; got != want {
			t.Errorf("strip=%q parsed %d, want %d", in, got, want)
		}
	}
}

func TestBuildFiltersKeepsStateInTheURL(t *testing.T) {
	t.Parallel()
	v := historyView{ns: "dev", name: "sandbox", tab: views.HistoryTabReviews,
		branchQ: url.Values{"branch": {"release"}},
		f:       historyFilter{Q: "gaps", By: "dev", Range: "7d"}}
	f := buildFilters(v, "Filter")
	hidden := map[string]string{}
	for _, h := range f.Hidden {
		hidden[h.Name] = h.Value
	}
	if hidden["branch"] != "release" || hidden["by"] != "dev" || hidden["range"] != "7d" || hidden["q"] != "" {
		t.Fatalf("hidden = %v", hidden)
	}
	if f.DateLabel != "Last 7 days" || !f.DateOn || !f.Active || f.ClearURL != "/dev/sandbox/history?branch=release" {
		t.Fatalf("filters = %+v", f)
	}
	if !f.ShowApproved || !strings.HasPrefix(f.ApproversURL, "/dev/sandbox/history/approvers?") {
		t.Fatalf("approvers url = %q", f.ApproversURL)
	}
	for _, o := range f.DateOptions {
		if o.Label == "Any time" && (strings.Contains(o.URL, "range=") || !strings.Contains(o.URL, "q=gaps")) {
			t.Fatalf("Any time option = %+v", o)
		}
	}
}

// TestHistoryFacetsFollowOtherFilters pins standard faceting: a search that
// narrows the list to one review leaves one lander in "Landed by", while a
// facet's own selection does not narrow that facet, and the strip ignores
// only the date filter.
func TestHistoryFacetsFollowOtherFilters(t *testing.T) {
	t.Parallel()
	c := newHistoryClock(time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC))
	people := newHistoryPeople(nil)
	es := []landedEntry{
		landed("R1", "alpha", 1, "2026-09-26T10:00:00Z", "L1"),
		landed("R2", "beta", 1, "2026-09-26T09:00:00Z", "L2"),
		landed("R3", "beta", 2, "2026-09-20T09:00:00Z", "L3"),
	}
	es[0].Rev.Title, es[1].Rev.Title, es[2].Rev.Title = "search box", "tabs", "tabs again"
	for i, by := range []string{refs.AutomergeULID, "", refs.AutomergeULID} {
		es[i].Rev.LandedByULID = by
	}
	v := historyView{ns: "dev", name: "sandbox", tab: views.HistoryTabReviews,
		f: historyFilter{Q: "search", Day: "2026-09-20"}}
	side := historyReviewsSide(context.Background(), v, es, people, nil, c)
	landedBy := side.Facets[0].Items
	// Only R1 matches the search, and the day filter (another filter) hides
	// it too.
	if len(landedBy) != 0 {
		t.Fatalf("landed by = %+v, want none (search and day keep nothing)", landedBy)
	}
	v.f.Day = ""
	side = historyReviewsSide(context.Background(), v, es, people, nil, c)
	if items := side.Facets[0].Items; len(items) != 1 || items[0].Person.Handle != "automerge" || items[0].Count != 1 {
		t.Fatalf("landed by = %+v, want automerge 1", items)
	}
	// The facet's own selection keeps its siblings listed.
	v.f = historyFilter{By: "automerge"}
	side = historyReviewsSide(context.Background(), v, es, people, nil, c)
	if items := side.Facets[0].Items; len(items) != 1 || items[0].Count != 2 || !items[0].On {
		t.Fatalf("landed by with its own selection = %+v", items)
	}
	// The strip follows the search but not the date filter.
	v.f = historyFilter{Q: "tabs", Day: "2026-09-20"}
	side = historyReviewsSide(context.Background(), v, es, people, nil, c)
	total := 0
	for _, b := range side.Bars {
		total += b.Count
	}
	if total != 2 {
		t.Fatalf("strip counts %d reviews, want 2 (both tabs reviews, any day)", total)
	}
	// A selected person nobody matches still shows, at zero, to be cleared.
	v.f = historyFilter{Q: "search", Author: "ghost"}
	side = historyReviewsSide(context.Background(), v, es, people, nil, c)
	if items := side.Facets[1].Items; len(items) != 1 || items[0].Person.Handle != "ghost" || items[0].Count != 0 || !items[0].On {
		t.Fatalf("author facet = %+v", items)
	}
}

// approvalsBy keeps only the active approvals of the landed reviews.
func TestApprovalsByKeepsActive(t *testing.T) {
	t.Parallel()
	sigs := &fakeSignals{sigs: map[string]gitserver.ReviewSignals{
		"R1": {LGTMs: map[string]projection.LGTM{"u1": {Status: "active"}, "u2": {Status: "withdrawn"}}},
		"R2": {LGTMs: map[string]projection.LGTM{"u3": {Status: "withdrawn"}}},
	}}
	es := []landedEntry{{Rev: &store.Review{ReviewID: "R1"}}, {Rev: &store.Review{ReviewID: "R2"}}}
	got, err := approvalsBy(context.Background(), sigs, devRepoID, es)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{"R1": {"u1"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("approvals = %v; want %v", got, want)
	}
	if !reflect.DeepEqual(sigs.asked, []string{"R1", "R2"}) {
		t.Errorf("asked signals for %v", sigs.asked)
	}
}
