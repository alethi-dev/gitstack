package server

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

func openEntry(branch string, v stackView, at time.Time, titles ...string) stackEntry {
	var reviews []views.RepoHomeReview
	for i, title := range titles {
		reviews = append(reviews, views.RepoHomeReview{ReviewID: "R" + strconv.Itoa(i+1) + branch, Title: title})
	}
	v.Branch, v.Reviews, v.At = branch, len(reviews), at
	return stackEntry{Branch: branch, State: views.StacksStateOpen, Reviews: reviews, At: at, Created: at, View: &v}
}

func rowBranches(l views.StacksList) []string {
	var out []string
	for _, r := range l.Rows {
		out = append(out, r.Group.BranchName)
	}
	return out
}

func chipCounts(l views.StacksList) map[string]int {
	out := map[string]int{}
	for _, c := range l.Filters {
		out[c.Key] = c.Count
	}
	return out
}

func TestBuildStacksListFilters(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	open := []stackEntry{
		openEntry("mine-ready", stackView{Mine: true, Ready: true, Approved: 1}, now.Add(-time.Hour), "billing: model"),
		openEntry("needs-me", stackView{NeedsYou: true}, now.Add(-2*time.Hour), "auth: login"),
		openEntry("failing", stackView{TopCheck: checks.StateFailure, Approved: 1}, now.Add(-3*time.Hour), "ci: fix"),
		openEntry("rebase", stackView{NeedsRebase: true, Approved: 1}, now.Add(-4*time.Hour), "db: migrate"),
		openEntry("old", stackView{Approved: 1}, now.Add(-10*24*time.Hour), "docs: readme"),
	}
	closed := []stackEntry{{Branch: "landed-one", State: views.StacksStateLanded, At: now.Add(-time.Hour),
		Reviews: []views.RepoHomeReview{{ReviewID: "R99", Title: "shipped"}}}}

	l, _ := buildStacksList("a", "r", stacksQuery{State: views.StacksStateOpen, Sort: views.StacksSortUpdated, Page: 1}, open, closed, true, now)
	want := map[string]int{"": 5, "mine": 1, "review": 1, "ready": 1, "stale": 1,
		// needs-me lacks its LGTM; failing and rebase are blocked outright.
		"blocked": 3}
	for k, n := range want {
		if chipCounts(l)[k] != n {
			t.Errorf("chip %q = %d; want %d (all %v)", k, chipCounts(l)[k], n, chipCounts(l))
		}
	}
	if l.States[0].Count != 6 || l.States[1].Count != 5 || l.States[2].Count != 1 || l.States[3].Count != 0 {
		t.Errorf("state counts = %+v", l.States)
	}
	if got := rowBranches(l); len(got) != 5 || got[0] != "mine-ready" || got[4] != "old" {
		t.Errorf("rows = %v; want newest update first", got)
	}
	if l.Rows[0].Status != views.StacksStatusReady || l.Rows[1].Status != views.StacksStatusNeedsYou ||
		l.Rows[2].Status != views.StacksStatusFailing || l.Rows[3].Status != views.StacksStatusRebase {
		t.Errorf("statuses = %s, %s, %s, %s", l.Rows[0].Status, l.Rows[1].Status, l.Rows[2].Status, l.Rows[3].Status)
	}

	for filter, branch := range map[string]string{"ready": "mine-ready", "review": "needs-me", "mine": "mine-ready", "stale": "old"} {
		l, _ := buildStacksList("a", "r", stacksQuery{State: views.StacksStateOpen, Filter: filter, Sort: views.StacksSortUpdated, Page: 1}, open, closed, true, now)
		if got := rowBranches(l); len(got) != 1 || got[0] != branch {
			t.Errorf("filter %s = %v; want [%s]", filter, got, branch)
		}
	}

	// The All tab lists open and closed stacks together, newest update
	// first, without the open-stack chips.
	l, _ = buildStacksList("a", "r", stacksQuery{State: views.StacksStateAll, Sort: views.StacksSortUpdated, Page: 1}, open, closed, true, now)
	if got := rowBranches(l); len(got) != 6 || got[0] != "landed-one" || got[1] != "mine-ready" || len(l.Filters) != 0 {
		t.Errorf("all rows = %v filters %v", got, l.Filters)
	}
	if l.Rows[0].Status != views.StacksStatusLanded || l.URL != "/a/r/stacks" {
		t.Errorf("all first row %s url %q", l.Rows[0].Status, l.URL)
	}

	// Search narrows every tab and chip count: by title substring, by R-id.
	l, _ = buildStacksList("a", "r", stacksQuery{State: views.StacksStateOpen, Q: "LOGIN", Sort: views.StacksSortUpdated, Page: 1}, open, closed, true, now)
	if got := rowBranches(l); len(got) != 1 || got[0] != "needs-me" || chipCounts(l)["ready"] != 0 {
		t.Errorf("q=LOGIN rows = %v chips %v", got, chipCounts(l))
	}
	l, _ = buildStacksList("a", "r", stacksQuery{State: views.StacksStateLanded, Q: "r99", Sort: views.StacksSortUpdated, Page: 1}, open, closed, true, now)
	if got := rowBranches(l); len(got) != 1 || got[0] != "landed-one" || l.States[0].Count != 1 || l.States[1].Count != 0 {
		t.Errorf("q=r99 rows = %v states %+v", got, l.States)
	}
}

// TestBuildStacksListIDSearch pins that an R-id search matches by prefix
// and by title, with the exact id's stack first whatever the sort.
func TestBuildStacksListIDSearch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	entry := func(branch, id, title string, age time.Duration) stackEntry {
		e := openEntry(branch, stackView{}, now.Add(-age), title)
		e.Reviews[0].ReviewID = id
		return e
	}
	open := []stackEntry{
		entry("long", "R1600", "billing", time.Hour),
		entry("other", "R2", "follow-up to r16", 2*time.Hour),
		entry("exact", "R16", "auth", 3*time.Hour),
		entry("mid", "R161", "docs", 4*time.Hour),
		entry("miss", "R17", "ci", 5*time.Hour),
	}
	for _, q := range []string{"R16", "r16"} {
		l, _ := buildStacksList("a", "r", stacksQuery{State: views.StacksStateAll, Q: q, Sort: views.StacksSortUpdated, Page: 1}, open, nil, true, now)
		if got, want := rowBranches(l), []string{"exact", "long", "other", "mid"}; !slices.Equal(got, want) {
			t.Errorf("q=%s rows = %v; want %v", q, got, want)
		}
	}
	l, _ := buildStacksList("a", "r", stacksQuery{State: views.StacksStateAll, Q: "R1600", Sort: views.StacksSortUpdated, Page: 1}, open, nil, true, now)
	if got := rowBranches(l); !slices.Equal(got, []string{"long"}) {
		t.Errorf("q=R1600 rows = %v; want [long]", got)
	}
}

func TestBuildStacksListSignedOutAndPaging(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	var open []stackEntry
	for i := range 60 {
		titles := []string{"t"}
		if i == 7 {
			titles = []string{"a", "b", "c"}
		}
		open = append(open, openEntry("b"+strconv.Itoa(i), stackView{}, now.Add(-time.Duration(i)*time.Minute), titles...))
	}

	l, visible := buildStacksList("a", "r", stacksQuery{State: views.StacksStateOpen, Sort: views.StacksSortUpdated, Page: 9}, open, nil, false, now)
	if l.Page != 3 || l.TotalPages != 3 || l.From != 51 || l.To != 60 || len(visible) != 10 {
		t.Errorf("page clamp: page %d of %d, rows %d-%d, visible %d", l.Page, l.TotalPages, l.From, l.To, len(visible))
	}
	if l.PrevURL != "/a/r/stacks?page=2&state=open" || l.NextURL != "" || l.URL != "/a/r/stacks?page=3&state=open" {
		t.Errorf("prev %q next %q url %q", l.PrevURL, l.NextURL, l.URL)
	}
	for _, c := range l.Filters {
		if c.Key == views.StacksFilterMine || c.Key == views.StacksFilterReview {
			t.Errorf("signed-out viewer offered chip %q", c.Key)
		}
	}

	l, _ = buildStacksList("a", "r", stacksQuery{State: views.StacksStateOpen, Sort: views.StacksSortSize, Page: 1}, open, nil, false, now)
	if got := rowBranches(l); got[0] != "b7" || got[1] != "b0" {
		t.Errorf("size sort = %v; want b7 (3 reviews) then newest", got[:2])
	}
}

func TestParseStacksQuery(t *testing.T) {
	t.Parallel()
	q := parseStacksQuery(url.Values{"state": {"bogus"}, "filter": {"mine"}, "sort": {"size"}, "page": {"-2"}, "q": {"  R12 "}}, false)
	if q.State != views.StacksStateAll || q.Filter != "" || q.Sort != views.StacksSortSize || q.Page != 1 || q.Q != "R12" {
		t.Errorf("signed out = %+v", q)
	}
	q = parseStacksQuery(url.Values{"state": {"open"}, "filter": {"mine"}}, true)
	if q.State != views.StacksStateOpen || q.Filter != views.StacksFilterMine {
		t.Errorf("open keeps its filters: %+v", q)
	}
	q = parseStacksQuery(url.Values{"filter": {"ready"}}, true)
	if q.State != views.StacksStateAll || q.Filter != "" {
		t.Errorf("all drops open filters: %+v", q)
	}
	q = parseStacksQuery(url.Values{"state": {"landed"}, "filter": {"ready"}}, true)
	if q.State != views.StacksStateLanded || q.Filter != "" {
		t.Errorf("landed drops open filters: %+v", q)
	}
	if got := stacksListURL("/a/r/stacks", stacksQuery{State: views.StacksStateOpen, Filter: "ready", Q: "x y", Sort: views.StacksSortUpdated, Page: 1}); got != "/a/r/stacks?filter=ready&q=x+y&state=open" {
		t.Errorf("url = %s", got)
	}
}

// reviewList is the git side's ListReviews over a fixed list, recording the
// filter it was asked with.
type reviewList struct {
	recs   []gitserver.ReviewRecord
	filter store.Filter
}

func (l *reviewList) ListReviews(_ context.Context, _ gitserver.RepoID, f store.Filter) ([]gitserver.ReviewRecord, error) {
	l.filter = f
	return l.recs, nil
}

// fakeSignals is the git side's Signals over a fixed map, recording the
// reviews it was asked for; err fails every read.
type fakeSignals struct {
	sigs  map[string]gitserver.ReviewSignals
	err   error
	asked []string
}

func (f *fakeSignals) Signals(_ context.Context, _ gitserver.RepoID, ids []string) (map[string]gitserver.ReviewSignals, error) {
	f.asked = append(f.asked, ids...)
	return f.sigs, f.err
}

// loadClosedStacks leaves out open reviews and branches with an open
// stack; a stack with any landed review is landed, one all abandoned is
// abandoned; reviews run in the order they closed, ties by position.
func TestLoadClosedStacks(t *testing.T) {
	t.Parallel()
	rev := func(id, branch, status, created, closed string, pos int) gitserver.ReviewRecord {
		r := store.Review{ReviewID: id, BranchName: branch, Status: status, CreatedAt: created, PositionInStack: pos, AuthorULID: "author-" + id, Title: "t" + id}
		if status == store.StatusAbandoned {
			r.AbandonedAt = closed
		} else {
			r.LandedAt = closed
		}
		return gitserver.ReviewRecord{Review: r}
	}
	list := &reviewList{recs: []gitserver.ReviewRecord{
		rev("R3", "mixed", store.StatusLanded, "2026-05-01T00:00:00Z", "2026-05-03T00:00:00Z", 2),
		rev("R2", "mixed", store.StatusAbandoned, "2026-04-30T00:00:00Z", "2026-05-02T00:00:00Z", 1),
		rev("R4", "dead", store.StatusAbandoned, "2026-05-01T00:00:00Z", "2026-05-02T00:00:00Z", 1),
		rev("R5", "partly", store.StatusLanded, "2026-05-01T00:00:00Z", "2026-05-02T00:00:00Z", 1),
		rev("R6", "wip", store.StatusOpen, "2026-05-01T00:00:00Z", "", 1),
		rev("R8", "tie", store.StatusLanded, "2026-05-01T00:00:00Z", "2026-05-02T00:00:00Z", 2),
		rev("R9", "tie", store.StatusLanded, "2026-05-01T00:00:00Z", "2026-05-02T00:00:00Z", 1),
	}}
	rec := &registry.Repo{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site"}
	got, err := loadClosedStacks(context.Background(), list, rec, map[string]bool{"partly": true})
	if err != nil {
		t.Fatal(err)
	}
	if list.filter.Repo != "alice/site" {
		t.Errorf("filter = %+v; want repo alice/site", list.filter)
	}
	if !list.filter.NoPatchsets {
		t.Errorf("filter = %+v; want NoPatchsets", list.filter)
	}
	slices.SortFunc(got, func(a, b stackEntry) int { return strings.Compare(a.Branch, b.Branch) })
	ids := func(e stackEntry) []string {
		var out []string
		for _, r := range e.Reviews {
			out = append(out, r.ReviewID)
		}
		return out
	}
	day := func(d int) time.Time { return time.Date(2026, 5, d, 0, 0, 0, 0, time.UTC) }
	want := []struct {
		branch, state, author string
		ids                   []string
		created, at           time.Time
	}{
		{"dead", views.StacksStateAbandoned, "author-R4", []string{"R4"}, day(1), day(2)},
		{"mixed", views.StacksStateLanded, "author-R2", []string{"R2", "R3"}, time.Date(2026, 4, 30, 0, 0, 0, 0, time.UTC), day(3)},
		{"tie", views.StacksStateLanded, "author-R9", []string{"R9", "R8"}, day(1), day(2)},
	}
	if len(got) != len(want) {
		t.Fatalf("closed stacks = %+v; want %d", got, len(want))
	}
	for i, w := range want {
		e := got[i]
		if e.Branch != w.branch || e.State != w.state || e.AuthorReview.AuthorULID != w.author || !reflect.DeepEqual(ids(e), w.ids) ||
			!e.Created.Equal(w.created) || !e.At.Equal(w.at) || e.View != nil {
			t.Errorf("stack %d = %+v (reviews %v); want %+v", i, e, ids(e), w)
		}
	}
	if u := got[1].Reviews[0].URL; u != "/alice/site/reviews/R2" {
		t.Errorf("review URL = %q", u)
	}
}

// decorateStacksRows names each row's author and sums open threads over an
// open stack's reviews, asking only for those; a closed row, and every row
// after a failed read, keeps its unknown count.
func TestDecorateStacksRows(t *testing.T) {
	t.Parallel()
	visible := []stackEntry{
		openEntry("feat", stackView{}, time.Time{}, "a", "b"),
		{Branch: "old", State: views.StacksStateLanded, AuthorReview: &store.Review{AuthorULID: refs.SystemULID}, Reviews: []views.RepoHomeReview{{ReviewID: "R9"}}},
	}
	rows := func() []views.StacksRow { return []views.StacksRow{{Threads: -1}, {Threads: -1}} }
	sigs := &fakeSignals{sigs: map[string]gitserver.ReviewSignals{"R1feat": {OpenThreads: 2}, "R2feat": {OpenThreads: 1}, "R9": {OpenThreads: 5}}}
	got := rows()
	decorateStacksRows(context.Background(), sigs, devRepoID, got, visible, newHistoryPeople(nil))
	if got[0].Threads != 3 || got[1].Threads != -1 || got[1].Author.Handle != "gitstack" {
		t.Errorf("rows = %+v", got)
	}
	if !reflect.DeepEqual(sigs.asked, []string{"R1feat", "R2feat"}) {
		t.Errorf("asked signals for %v; want the open stack's reviews", sigs.asked)
	}

	got = rows()
	decorateStacksRows(context.Background(), &fakeSignals{err: errors.New("boom")}, devRepoID, got, visible, newHistoryPeople(nil))
	if got[0].Threads != -1 || got[1].Threads != -1 {
		t.Errorf("rows after a failed read = %+v; want counts unknown", got)
	}
}

var devRepoID = repotest.RepoID("dev", "repo")
