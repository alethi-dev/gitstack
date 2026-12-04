package server

import (
	"cmp"
	"context"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The repo's stacks page (/{ns}/{name}/stacks): every stack as a searchable,
// filterable, paged table, every state together unless a tab narrows it.
// Open stacks come from the dashboard's per-stack
// evaluation (evaluateDashboardRepo), so a stack reads "ready" or "needs
// your review" here exactly when the dashboard says so; landed and abandoned
// stacks are the closed reviews grouped by branch.

// stacksPageSize is how many stacks one page of the table shows.
const stacksPageSize = 25

// stacksStaleAfter is how long an open stack may go without a push before
// the Stale filter lists it.
const stacksStaleAfter = 7 * 24 * time.Hour

// stacksQuery is the table state the URL carries.
type stacksQuery struct {
	State  string // views.StacksState*, All by default
	Filter string // views.StacksFilter*, "" for every open stack; Open only
	Q      string
	Sort   string // views.StacksSort*
	Page   int
}

// parseStacksQuery reads the table state from the URL, dropping values it
// doesn't know. A signed-out visitor has no stacks of their own and no
// reviews waiting on them, so those filters fall back to every stack.
func parseStacksQuery(v url.Values, signedIn bool) stacksQuery {
	q := stacksQuery{State: views.StacksStateAll, Sort: views.StacksSortUpdated, Page: 1}
	switch s := v.Get("state"); s {
	case views.StacksStateOpen, views.StacksStateLanded, views.StacksStateAbandoned:
		q.State = s
	}
	if q.State == views.StacksStateOpen {
		switch f := v.Get("filter"); f {
		case views.StacksFilterMine, views.StacksFilterReview:
			if signedIn {
				q.Filter = f
			}
		case views.StacksFilterReady, views.StacksFilterBlocked, views.StacksFilterStale:
			q.Filter = f
		}
	}
	switch s := v.Get("sort"); s {
	case views.StacksSortCreated, views.StacksSortSize:
		q.Sort = s
	}
	q.Q = strings.TrimSpace(v.Get("q"))
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 1 {
		q.Page = n
	}
	return q
}

// stacksListURL links base with q, leaving defaults out of the URL.
func stacksListURL(base string, q stacksQuery) string {
	v := url.Values{}
	if q.State != views.StacksStateAll {
		v.Set("state", q.State)
	}
	if q.Filter != "" {
		v.Set("filter", q.Filter)
	}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if q.Sort != views.StacksSortUpdated {
		v.Set("sort", q.Sort)
	}
	if q.Page > 1 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

// stackEntry is one stack, open or closed, before rendering.
type stackEntry struct {
	Branch string
	// Label is Branch as the page names it (views.StackLabel), which a
	// search matches; "" reads as Branch.
	Label       string
	State       string
	Description string
	// Reviews run bottom-up; for a closed stack, in the order they closed.
	Reviews []views.RepoHomeReview
	// AuthorReview is the review whose author the stack is credited to.
	AuthorReview *store.Review
	Created      time.Time
	At           time.Time
	// Base is the branch a closed stack landed into (its last review's
	// base, else the repo's default branch), for its stack card; "" for
	// an open stack.
	Base string
	// View is the open stack's evaluation; nil for a closed stack.
	View *stackView
}

// openStackEntries wraps the evaluated open stacks, taking each one's
// description and base review from the repo facts.
func openStackEntries(open []stackView, facts *repoFacts) []stackEntry {
	desc := map[string]string{}
	base := map[string]*store.Review{}
	if facts != nil {
		for _, st := range facts.Stacks {
			desc[st.Branch] = st.Description
			if len(st.Reviews) > 0 {
				base[st.Branch] = st.Reviews[0]
			}
		}
	}
	out := make([]stackEntry, 0, len(open))
	for i := range open {
		v := &open[i]
		out = append(out, stackEntry{
			Branch: v.Branch, State: views.StacksStateOpen, Description: desc[v.Branch],
			Reviews: v.Entries, AuthorReview: base[v.Branch], Created: v.Created, At: v.At, View: v,
		})
	}
	return out
}

// reviewLister is the part of the git side's review reads
// (gitserver.ReviewReads) that lists a repo's reviews.
type reviewLister interface {
	ListReviews(ctx context.Context, repo gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error)
}

// loadClosedStacks groups the repo's landed and abandoned reviews by branch,
// leaving out branches that still have open reviews (a partly landed stack
// is open). A stack with any landed review is landed; one whose reviews were
// all abandoned is abandoned. A branch name reused for a later stack folds
// into one row.
func loadClosedStacks(ctx context.Context, reviews reviewLister, rec *registry.Repo, open map[string]bool) ([]stackEntry, error) {
	recs, err := reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), NoPatchsets: true})
	if err != nil {
		return nil, err
	}
	all := reviewsOf(recs)
	byBranch := map[string][]*store.Review{}
	for _, rv := range all {
		if rv.Status == store.StatusOpen || open[rv.BranchName] {
			continue
		}
		byBranch[rv.BranchName] = append(byBranch[rv.BranchName], rv)
	}
	out := make([]stackEntry, 0, len(byBranch))
	for branch, revs := range byBranch {
		sort.SliceStable(revs, func(i, j int) bool {
			ai, aj := reviewClosedAt(revs[i]), reviewClosedAt(revs[j])
			if !ai.Equal(aj) {
				return ai.Before(aj)
			}
			if revs[i].PositionInStack != revs[j].PositionInStack {
				return revs[i].PositionInStack < revs[j].PositionInStack
			}
			return reviewNum(revs[i].ReviewID) < reviewNum(revs[j].ReviewID)
		})
		e := stackEntry{Branch: branch, State: views.StacksStateAbandoned, AuthorReview: revs[0]}
		for _, rv := range revs {
			if rv.Status == store.StatusLanded {
				e.State = views.StacksStateLanded
			}
			if at := reviewClosedAt(rv); at.After(e.At) {
				e.At = at
			}
			if c, err := time.Parse(time.RFC3339, rv.CreatedAt); err == nil && (e.Created.IsZero() || c.Before(e.Created)) {
				e.Created = c
			}
			e.Reviews = append(e.Reviews, views.RepoHomeReview{
				ReviewID: rv.ReviewID, Title: rv.Title, BranchName: branch,
				URL: dashboardReviewURL(rec, rv.ReviewID), Status: rv.Status,
				PRNumber: prNumber(rv.Origin, rv.OriginRef),
			})
			if rv.BaseBranch != "" {
				e.Base = rv.BaseBranch
			}
		}
		if e.Base == "" {
			e.Base = rec.BaseBranch()
		}
		out = append(out, e)
	}
	return out, nil
}

// reviewClosedAt is when a review landed or was abandoned.
func reviewClosedAt(rv *store.Review) time.Time {
	at := rv.LandedAt
	if rv.Status == store.StatusAbandoned {
		at = rv.AbandonedAt
	}
	t, _ := time.Parse(time.RFC3339, at)
	return t
}

// matchesStackQuery reports whether e matches the search box: a
// case-insensitive substring of the branch, the description, or a review
// title, or, for an R-id, a review whose id starts with it (R16 finds R16,
// R161, and R1600).
func matchesStackQuery(e stackEntry, q string) bool {
	if q == "" {
		return true
	}
	if id, err := reviewid.ParseID(q); err == nil {
		for _, r := range e.Reviews {
			if strings.HasPrefix(r.ReviewID, id) {
				return true
			}
		}
	}
	q = strings.ToLower(q)
	if strings.Contains(strings.ToLower(cmp.Or(e.Label, e.Branch)), q) || strings.Contains(strings.ToLower(e.Description), q) {
		return true
	}
	for _, r := range e.Reviews {
		if strings.Contains(strings.ToLower(r.Title), q) {
			return true
		}
	}
	return false
}

// matchesStackFilter reports whether the open stack e passes filter.
func matchesStackFilter(e stackEntry, filter string, now time.Time) bool {
	v := e.View
	if v == nil {
		return filter == ""
	}
	switch filter {
	case views.StacksFilterMine:
		return v.Mine
	case views.StacksFilterReview:
		return v.NeedsYou
	case views.StacksFilterReady:
		return v.Ready
	case views.StacksFilterBlocked:
		return stackBlocked(*v)
	case views.StacksFilterStale:
		return !e.At.IsZero() && now.Sub(e.At) >= stacksStaleAfter
	}
	return true
}

// holdsReview reports whether e holds review id.
func holdsReview(e stackEntry, id string) bool {
	for _, r := range e.Reviews {
		if r.ReviewID == id {
			return true
		}
	}
	return false
}

// stackBlocked: the stack can't land as it stands, because its checks fail,
// a review needs a rebase, or a review is missing an LGTM the viewer can't
// land past.
func stackBlocked(v stackView) bool {
	return !v.Ready && (v.TopCheck == checks.StateFailure || v.NeedsRebase || (v.Approved < v.Reviews && !v.Bypass))
}

// sortStackEntries orders es by sortKey, newest first, with the branch name
// breaking ties so rows never shuffle between renders.
func sortStackEntries(es []stackEntry, sortKey string) {
	sort.SliceStable(es, func(i, j int) bool {
		a, b := es[i], es[j]
		switch sortKey {
		case views.StacksSortCreated:
			if !a.Created.Equal(b.Created) {
				return a.Created.After(b.Created)
			}
		case views.StacksSortSize:
			if len(a.Reviews) != len(b.Reviews) {
				return len(a.Reviews) > len(b.Reviews)
			}
		}
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Branch < b.Branch
	})
}

// stackOpenStatus is an open row's status in words. What waits on the
// viewer comes first, as on the dashboard; then what blocks landing.
func stackOpenStatus(v stackView) string {
	switch {
	case v.NeedsYou:
		return views.StacksStatusNeedsYou
	case v.NeedsRebase:
		return views.StacksStatusRebase
	case v.TopCheck == checks.StateFailure:
		return views.StacksStatusFailing
	case v.Ready:
		return views.StacksStatusReady
	case v.TopCheck == checks.StatePending:
		return views.StacksStatusRunning
	case v.Approved < v.Reviews && !v.Bypass:
		return views.StacksStatusNeedsLGTM
	default:
		return views.StacksStatusChecks
	}
}

// stacksFilterDefs are the open-stack chips in toolbar order. mine and
// review only show to a signed-in viewer.
var stacksFilterDefs = []struct {
	key, label, title string
	personal          bool
}{
	{"", "All", "Every open stack", false},
	{views.StacksFilterMine, "Mine", "Stacks you authored", true},
	{views.StacksFilterReview, "Needs my review", "A review waits on your LGTM", true},
	{views.StacksFilterReady, "Ready to land", "Every review approved and checks passing", false},
	{views.StacksFilterBlocked, "Blocked", "Checks failing, a rebase pending, or an LGTM missing", false},
	{views.StacksFilterStale, "Stale", "No push in 7 days", false},
}

// buildStacksList filters, sorts, and pages the stacks for q. It returns the
// list with its tabs, chips, and pager, plus the entries on the visible
// page, in row order, for the caller to decorate (authors, threads).
func buildStacksList(ns, name string, q stacksQuery, open, closed []stackEntry, signedIn bool, now time.Time) (views.StacksList, []stackEntry) {
	base := views.RepoStacksURL(ns, name)
	var searched []stackEntry
	stateCounts := map[string]int{}
	for _, es := range [][]stackEntry{open, closed} {
		for _, e := range es {
			if !matchesStackQuery(e, q.Q) {
				continue
			}
			stateCounts[e.State]++
			stateCounts[views.StacksStateAll]++
			if q.State == views.StacksStateAll || e.State == q.State {
				searched = append(searched, e)
			}
		}
	}

	out := views.StacksList{BaseURL: base, Namespace: ns, Name: name, State: q.State, Filter: q.Filter, Query: q.Q, Sort: q.Sort}
	for _, st := range []struct{ key, label string }{
		{views.StacksStateAll, "All"},
		{views.StacksStateOpen, "Open"},
		{views.StacksStateLanded, "Landed"},
		{views.StacksStateAbandoned, "Abandoned"},
	} {
		tq := stacksQuery{State: st.key, Q: q.Q, Sort: q.Sort, Page: 1}
		out.States = append(out.States, views.StacksTab{
			Key: st.key, Label: st.label, URL: stacksListURL(base, tq),
			Count: stateCounts[st.key], Active: st.key == q.State,
		})
	}

	var matched []stackEntry
	if q.State == views.StacksStateOpen {
		for _, def := range stacksFilterDefs {
			if def.personal && !signedIn {
				continue
			}
			n := 0
			for _, e := range searched {
				if matchesStackFilter(e, def.key, now) {
					n++
				}
			}
			fq := stacksQuery{State: q.State, Filter: def.key, Q: q.Q, Sort: q.Sort, Page: 1}
			out.Filters = append(out.Filters, views.StacksTab{
				Key: def.key, Label: def.label, Title: def.title, URL: stacksListURL(base, fq),
				Count: n, Active: def.key == q.Filter,
			})
		}
		for _, e := range searched {
			if matchesStackFilter(e, q.Filter, now) {
				matched = append(matched, e)
			}
		}
	} else {
		matched = searched
	}
	sortStackEntries(matched, q.Sort)
	// The stack holding the exact R-id comes first; the ones a longer id
	// matched follow in sort order.
	if id, err := reviewid.ParseID(q.Q); err == nil {
		sort.SliceStable(matched, func(i, j int) bool {
			return holdsReview(matched[i], id) && !holdsReview(matched[j], id)
		})
	}

	total := len(matched)
	out.Total = total
	out.TotalPages = max(1, (total+stacksPageSize-1)/stacksPageSize)
	q.Page = min(max(q.Page, 1), out.TotalPages)
	out.Page = q.Page
	out.URL = stacksListURL(base, q)
	start := (q.Page - 1) * stacksPageSize
	end := min(start+stacksPageSize, total)
	if total > 0 {
		out.From, out.To = start+1, end
	}
	pageURL := func(n int) string {
		pq := q
		pq.Page = n
		return stacksListURL(base, pq)
	}
	out.Pages = pagerLinks(q.Page, out.TotalPages, pageURL)
	if q.Page > 1 {
		out.PrevURL = pageURL(q.Page - 1)
	}
	if q.Page < out.TotalPages {
		out.NextURL = pageURL(q.Page + 1)
	}

	visible := matched[start:end]
	for _, e := range visible {
		out.Rows = append(out.Rows, stacksRow(e, ns, name, now))
	}
	out.EmptyMessage = stacksEmptyMessage(q, stateCounts[q.State], total)
	return out, visible
}

// stacksRow renders one entry, without the author and thread count the
// caller resolves for the visible page only.
func stacksRow(e stackEntry, ns, name string, now time.Time) views.StacksRow {
	row := views.StacksRow{
		Group: views.RepoHomeBranchGroup{
			BranchName:      e.Branch,
			BranchURL:       repoBranchURL(ns, name, e.Branch),
			Active:          true,
			OpenReviewCount: len(e.Reviews),
			Reviews:         e.Reviews,
			Description:     e.Description,
		},
		State:   e.State,
		Snippet: stackSnippet(e.Description),
		Reviews: len(e.Reviews),
		Threads: -1,
	}
	if !e.At.IsZero() {
		row.Group.LastActivity = relativeTimeShort(e.At)
		row.Updated = agoLabel(e.At, now)
		row.UpdatedTitle = e.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	switch e.State {
	case views.StacksStateLanded:
		row.Status = views.StacksStatusLanded
		row.Group.Closed, row.Group.Base = e.State, e.Base
	case views.StacksStateAbandoned:
		row.Status = views.StacksStatusAbandoned
		row.Group.Closed, row.Group.Base = e.State, e.Base
	default:
		row.Approved = e.View.LGTMd
		row.Status = stackOpenStatus(*e.View)
		if row.Status == views.StacksStatusNeedsLGTM {
			row.StatusText, row.StatusTitle = e.View.ApprovalShort, e.View.Approval
		}
	}
	return row
}

// stackSnippet is a description's opening paragraph on one line.
func stackSnippet(desc string) string {
	desc = strings.TrimSpace(desc)
	if i := strings.Index(desc, "\n\n"); i >= 0 {
		desc = desc[:i]
	}
	return strings.Join(strings.Fields(desc), " ")
}

// stacksEmptyMessage says why the table is empty: nothing in this state at
// all, or nothing matching the search and filter.
func stacksEmptyMessage(q stacksQuery, inState, total int) string {
	if total > 0 {
		return ""
	}
	if inState == 0 && q.Q == "" {
		switch q.State {
		case views.StacksStateAll:
			return "No stacks yet. Push a branch and carve it into reviews with gs review create."
		case views.StacksStateLanded:
			return "No stacks have landed yet."
		case views.StacksStateAbandoned:
			return "No abandoned stacks."
		default:
			return "No open stacks. Push a branch and carve it into reviews with gs review create."
		}
	}
	if q.Q != "" {
		noun := "stack"
		if q.State != views.StacksStateAll {
			noun = q.State + " stack"
		}
		return "No " + noun + " matches \"" + q.Q + "\"."
	}
	return "No open stack matches this filter."
}
