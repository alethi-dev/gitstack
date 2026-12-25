package server

import (
	"maps"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The dashboard's Reviews view: one row per open stack (or branch with
// commits not yet in a review) in the viewer's working set, built from the
// same evaluation as the queue (evaluateDashboard), so a row needs the
// viewer exactly when the queue says so. The filters count over the whole
// working set; the text filter, sort, and pager work like the repo table's
// and live in the URL.

// dashboardReviewQuery is the Reviews view state carried in the URL. Like
// the repo table's it parses leniently and the builder clamps the page.
type dashboardReviewQuery struct {
	Filter string // views.DashboardReviews* filter
	Query  string
	Sort   string // views.DashboardReviewsSortPriority or ...SortUpdated
	Page   int
	// PerPage is as on dashboardRepoQuery: never in a URL.
	PerPage int
}

// dashboardReviewFilters are the chips in order, with their labels.
var dashboardReviewFilters = []struct{ key, label string }{
	{views.DashboardReviewsNeedsYou, "Needs you"},
	{views.DashboardReviewsMine, "Mine"},
	{views.DashboardReviewsWaiting, "Waiting"},
	{views.DashboardReviewsOpen, "All open"},
	{views.DashboardReviewsLanded, "Landed"},
}

func parseDashboardReviewQuery(v url.Values) dashboardReviewQuery {
	q := dashboardReviewQuery{
		Filter: views.DashboardReviewsNeedsYou,
		Query:  strings.TrimSpace(v.Get("q")),
		Sort:   views.DashboardReviewsSortPriority,
		Page:   1,
	}
	f := v.Get("filter")
	for _, def := range dashboardReviewFilters {
		if f == def.key {
			q.Filter = f
		}
	}
	if v.Get("sort") == views.DashboardReviewsSortUpdated {
		q.Sort = views.DashboardReviewsSortUpdated
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil {
		q.Page = n
	}
	if len(q.Query) > dashboardFilterMaxLen {
		q.Query = q.Query[:dashboardFilterMaxLen]
	}
	return q
}

// dashboardReviewsURL links base to the Reviews view at q. The view is
// always named, since a bare URL opens Repositories; every other default
// is left out.
func dashboardReviewsURL(base string, q dashboardReviewQuery) string {
	v := url.Values{"view": {views.DashboardViewReviews}}
	if q.Filter != "" && q.Filter != views.DashboardReviewsNeedsYou {
		v.Set("filter", q.Filter)
	}
	if q.Query != "" {
		v.Set("q", q.Query)
	}
	if q.Sort != "" && q.Sort != views.DashboardReviewsSortPriority {
		v.Set("sort", q.Sort)
	}
	if q.Page > 1 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	return base + "?" + v.Encode()
}

// dashboardReviewEntry is one row before rendering: an open stack, or a
// branch whose only queue item is its uncovered commits.
type dashboardReviewEntry struct {
	Repo   *registry.Repo
	Branch string
	// Items are the stack's queue items in queue order; nil when nothing
	// in it waits on the viewer. Rank is the first item's queue position.
	Items []queueItem
	Rank  int
	// View is the open stack's evaluation; nil for a branch with only
	// uncovered commits, and for a landed stack, which Landed holds.
	View   *stackView
	Landed *landedStack
	// LandedMine marks a landed stack the viewer authored.
	LandedMine bool
	At         time.Time
}

// needsViewer reports that something in the entry waits on the viewer.
func (e dashboardReviewEntry) needsViewer() bool { return len(e.Items) > 0 }

// dashboardReviewEntries folds the sorted queue, the evaluated stacks, and
// the recently landed ones into one entry per stack (repo and branch). A
// stack's queue items share its row, under the first one's reason; an
// uncovered-commits item for a branch with no open reviews gets a row of
// its own. A partly landed stack is open, so landed reviews on a branch
// that still has an open stack are left out, as on the stacks page.
func dashboardReviewEntries(viewerULID string, queue []queueItem, stacks map[string][]stackView, landed map[string][]landedStack, repos []registry.Repo) []dashboardReviewEntry {
	recs := map[string]*registry.Repo{}
	for i := range repos {
		recs[repos[i].QualifiedName()] = &repos[i]
	}
	key := func(repo, branch string) string { return repo + "\x00" + branch }
	byKey := map[string]int{}
	var out []dashboardReviewEntry
	for _, name := range slices.Sorted(maps.Keys(stacks)) {
		rec := recs[name]
		if rec == nil {
			continue
		}
		for i := range stacks[name] {
			v := &stacks[name][i]
			byKey[key(name, v.Branch)] = len(out)
			out = append(out, dashboardReviewEntry{Repo: rec, Branch: v.Branch, View: v, At: v.At, Rank: -1})
		}
	}
	for rank, it := range queue {
		k := key(it.Repo.QualifiedName(), it.Branch)
		i, ok := byKey[k]
		if !ok {
			byKey[k] = len(out)
			out = append(out, dashboardReviewEntry{Repo: it.Repo, Branch: it.Branch, At: it.At, Rank: rank})
			i = len(out) - 1
		}
		if out[i].Rank < 0 {
			out[i].Rank = rank
		}
		out[i].Items = append(out[i].Items, it)
	}
	for _, name := range slices.Sorted(maps.Keys(landed)) {
		rec := recs[name]
		if rec == nil {
			continue
		}
		for i := range landed[name] {
			l := &landed[name][i]
			if _, open := byKey[key(name, l.Branch)]; open {
				continue
			}
			out = append(out, dashboardReviewEntry{Repo: rec, Branch: l.Branch, Landed: l, LandedMine: viewerULID != "" && l.Author == viewerULID, At: l.At, Rank: -1})
		}
	}
	return out
}

// matchesReviewFilter reports whether e belongs under filter.
func matchesReviewFilter(e dashboardReviewEntry, filter string) bool {
	switch filter {
	case views.DashboardReviewsNeedsYou:
		return e.needsViewer()
	case views.DashboardReviewsMine:
		// A branch with only uncovered commits is in the queue because it
		// is the viewer's.
		return e.Landed == nil && (e.View == nil || e.View.Mine)
	case views.DashboardReviewsWaiting:
		return e.View != nil && e.View.Mine && !e.View.Muted && !e.needsViewer() && e.View.Approved < e.View.Reviews
	case views.DashboardReviewsOpen:
		return e.Landed == nil
	case views.DashboardReviewsLanded:
		return e.Landed != nil
	}
	return false
}

// matchesReviewQuery reports whether e matches the text filter: an R-id
// matches a stack holding that review; anything else is a case-insensitive
// substring of the branch, the repo, the stack title, or a review title.
func matchesReviewQuery(e dashboardReviewEntry, q string) bool {
	if q == "" {
		return true
	}
	var reviews []views.RepoHomeReview
	title := ""
	if e.View != nil {
		reviews, title = e.View.Entries, e.View.Title
	}
	if e.Landed != nil {
		for _, r := range e.Landed.Reviews {
			reviews = append(reviews, views.RepoHomeReview{ReviewID: r.ReviewID, Title: r.Title})
		}
	}
	if id, err := reviewid.ParseID(q); err == nil {
		for _, r := range reviews {
			if r.ReviewID == id {
				return true
			}
		}
		return false
	}
	q = strings.ToLower(q)
	for _, s := range []string{e.Branch, e.Repo.QualifiedName(), title} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	for _, r := range reviews {
		if strings.Contains(strings.ToLower(r.Title), q) {
			return true
		}
	}
	for _, it := range e.Items {
		if strings.Contains(strings.ToLower(it.Title), q) {
			return true
		}
	}
	return false
}

// sortReviewEntries orders es. Priority puts what needs the viewer first,
// in queue order, then the rest as the repo table's chips sort (status,
// then newest); Updated is newest first. The repo and branch break ties.
func sortReviewEntries(es []dashboardReviewEntry, sortKey string) {
	sort.SliceStable(es, func(i, j int) bool {
		a, b := es[i], es[j]
		if sortKey == views.DashboardReviewsSortPriority {
			if a.needsViewer() != b.needsViewer() {
				return a.needsViewer()
			}
			if a.needsViewer() && a.Rank != b.Rank {
				return a.Rank < b.Rank
			}
			if a.View != nil && b.View != nil && stackStatusRank[a.View.Status] != stackStatusRank[b.View.Status] {
				return stackStatusRank[a.View.Status] < stackStatusRank[b.View.Status]
			}
		}
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Repo.QualifiedName()+"\x00"+a.Branch < b.Repo.QualifiedName()+"\x00"+b.Branch
	})
}

// buildDashboardReviewList renders one page of the Reviews view. marks maps
// a namespace to its tint and avatar; handleOf names a stack's author on the All open
// rows.
func buildDashboardReviewList(base string, entries []dashboardReviewEntry, q dashboardReviewQuery, marks map[string]dashboardNamespace, handleOf func(string) string, now time.Time) views.DashboardReviewList {
	out := views.DashboardReviewList{BaseURL: base, Filter: q.Filter, Query: q.Query, Sort: q.Sort}
	for _, def := range dashboardReviewFilters {
		n := 0
		for _, e := range entries {
			if matchesReviewFilter(e, def.key) {
				n++
			}
		}
		fq := dashboardReviewQuery{Filter: def.key, Query: q.Query, Sort: q.Sort, Page: 1}
		out.Filters = append(out.Filters, views.DashboardReviewFilterTab{
			Key: def.key, Label: def.label, Count: n, URL: dashboardReviewsURL(base, fq), Active: def.key == q.Filter,
		})
	}

	var matched []dashboardReviewEntry
	for _, e := range entries {
		if matchesReviewFilter(e, q.Filter) && matchesReviewQuery(e, q.Query) {
			matched = append(matched, e)
		}
	}
	sortReviewEntries(matched, q.Sort)

	total := len(matched)
	out.Total = total
	size := pageSizeOr(q.PerPage)
	out.PageSize = size
	out.TotalPages = max(1, (total+size-1)/size)
	q.Page = min(max(q.Page, 1), out.TotalPages)
	out.Page = q.Page
	start := (q.Page - 1) * size
	end := min(start+size, total)
	if total > 0 {
		out.From, out.To = start+1, end
	}
	pageURL := func(n int) string {
		pq := q
		pq.Page = n
		return dashboardReviewsURL(base, pq)
	}
	out.Pages = pagerLinks(q.Page, out.TotalPages, pageURL)
	if q.Page > 1 {
		out.PrevURL = pageURL(q.Page - 1)
	}
	if q.Page < out.TotalPages {
		out.NextURL = pageURL(q.Page + 1)
	}
	if q.Page == 1 && q.Sort == views.DashboardReviewsSortPriority && end > start {
		e := matched[start]
		out.Lead = views.DashboardReviewKey(e.Repo.Namespace, e.Repo.Name, e.Branch)
	}
	var cards []string
	for i, e := range matched[start:end] {
		row := dashboardReviewRow(e, q.Filter, marks, handleOf, now)
		if row.Card {
			cards = append(cards, row.Namespace+"/"+row.Name+":"+row.Branch)
		}
		// The first stack in priority order that needs the viewer is the
		// next thing to do: its button is the one primary action.
		if start+i == 0 && q.Sort == views.DashboardReviewsSortPriority && e.needsViewer() {
			row.ActionTone = views.DashboardActionPrimary
		}
		out.Rows = append(out.Rows, row)
	}
	if len(cards) > 0 {
		out.CardsURL = views.DashboardStackCardsURL(cards)
	}
	out.EmptyMessage = dashboardReviewsEmpty(q)
	return out
}

// dashboardReviewRow renders one entry.
func dashboardReviewRow(e dashboardReviewEntry, filter string, marks map[string]dashboardNamespace, handleOf func(string) string, now time.Time) views.DashboardReviewRow {
	mark, ok := marks[e.Repo.Namespace]
	if !ok {
		mark.Tint = dashboardNeutralTint
	}
	row := views.DashboardReviewRow{
		Namespace: e.Repo.Namespace, Name: e.Repo.Name, Tint: mark.Tint, AvatarURL: mark.AvatarURL, Branch: e.Branch,
		Group:      views.RepoHomeBranchGroup{BranchName: e.Branch},
		ActionTone: views.DashboardActionSecondary,
	}
	for _, def := range dashboardReviewFilters {
		if matchesReviewFilter(e, def.key) {
			row.In = append(row.In, def.key)
		}
	}
	at := e.At
	if e.needsViewer() {
		first := e.Items[0]
		row.Detail = first.Detail
		row.Action, row.ActionURL = first.Action, first.ActionURL
		at = first.At
		var ids []string
		for _, it := range e.Items {
			if it.ReviewID != "" {
				ids = append(ids, it.ReviewID)
			}
		}
		if len(ids) > 1 {
			sort.Slice(ids, func(i, j int) bool { return reviewNum(ids[i]) < reviewNum(ids[j]) })
			// Right after who asked ("from bob"), ahead of the counts the
			// row may truncate.
			need := strings.Join(ids, ", ") + " need you"
			if lead, rest, ok := strings.Cut(row.Detail, " · "); ok {
				row.Detail = lead + " · " + need + " · " + rest
			} else {
				row.Detail += " · " + need
			}
		}
	}
	if v := e.View; v != nil {
		row.Group = dashboardStackGroup(*v, now)
		top := v.Entries[len(v.Entries)-1]
		row.Title, row.TitleURL = top.Title, v.URL
		if row.Title == "" {
			row.Title = e.Branch
		}
		row.Card = true
		if !e.needsViewer() {
			row.Detail = dashboardIdleDetail(*v)
			row.Action, row.ActionURL, row.ActionTone = "Open stack", v.URL, views.DashboardActionQuiet
		}
		if filter == views.DashboardReviewsOpen {
			// Name the author unless the detail already does ("from bob").
			who := "yours"
			if !v.Mine {
				who = v.AuthorName
			}
			if !strings.HasPrefix(row.Detail, "from ") && !strings.HasPrefix(row.Detail, "by ") {
				row.Detail = who + " · " + row.Detail
			}
		}
	} else if l := e.Landed; l != nil {
		row.Group = landedStackGroup(e.Repo, *l, now)
		top := row.Group.Reviews[len(row.Group.Reviews)-1]
		row.Landed, row.Card = true, true
		row.Title, row.TitleURL = top.Title, top.URL
		who := "yours"
		if !e.LandedMine {
			who = handleOf(l.Author)
		}
		row.Detail = who + " · " + pluralCount(len(l.Reviews), "review", "reviews") + " landed"
		row.Action, row.ActionURL, row.ActionTone = "Open stack", top.URL, views.DashboardActionQuiet
	} else if len(e.Items) > 0 {
		// Commits on a branch with no open review: the branch stands in
		// for the chip and title, and line two counts the commits.
		first := e.Items[0]
		row.Title, row.TitleURL = e.Branch, first.TitleURL
		row.Detail = strings.TrimSuffix(first.Title, " on "+e.Branch) + " · not in a review"
		if filter == views.DashboardReviewsOpen {
			row.Detail = "yours · " + row.Detail
		}
	}
	if !at.IsZero() {
		row.Age = strings.TrimSuffix(agoLabel(at, now), " ago")
		row.AgeTitle = at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return row
}

// dashboardIdleDetail is line two of an open stack nothing in which waits
// on the viewer: where it stands, then what its approvals still need. For
// the viewer's own stack that is who it waits on ("waiting on dev2") or
// that nobody was asked; otherwise "in review". The approval note can
// already name who it waits on, so the lead is left out then; an approved
// stack just says so.
func dashboardIdleDetail(v stackView) string {
	if v.Approval == "" {
		return "approved, not landed"
	}
	lead := "in review"
	if v.Mine && v.Approved < v.Reviews {
		switch {
		case strings.HasPrefix(v.ApprovalShort, "Waiting on "):
			lead = "waiting on " + strings.TrimPrefix(v.ApprovalShort, "Waiting on ")
		case len(v.WaitingOn) == 1:
			lead = "waiting on " + v.WaitingOn[0]
		case len(v.WaitingOn) > 1:
			lead = "waiting on " + v.WaitingOn[0] + " +" + strconv.Itoa(len(v.WaitingOn)-1)
		case !v.Requested:
			lead = "no reviewer yet"
		}
	}
	if strings.Contains(strings.ToLower(v.Approval), lead) {
		return v.Approval
	}
	return lead + " · " + v.Approval
}

// dashboardReviewsEmpty explains an empty Reviews page.
func dashboardReviewsEmpty(q dashboardReviewQuery) string {
	if q.Query != "" {
		return "No stacks match \"" + q.Query + "\"."
	}
	switch q.Filter {
	case views.DashboardReviewsNeedsYou:
		return "Nothing needs you right now."
	case views.DashboardReviewsMine:
		return "You have no open stacks."
	case views.DashboardReviewsWaiting:
		return "None of your stacks is waiting on a review."
	case views.DashboardReviewsLanded:
		return "Nothing landed in the last 14 days."
	default:
		return "No open stacks in your repositories."
	}
}
