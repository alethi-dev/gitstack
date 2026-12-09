package server

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The dashboard repo table: which namespaces it spans, the scope / filter /
// sort / page state carried in the URL, and the pure builder that turns the
// viewer's repos into one rendered page.

// dashboardRepoQuery is the repo-table state carried in the URL. It is parsed
// leniently: anything unrecognized falls back to the default view rather
// than erroring, and the builder clamps what parses.
type dashboardRepoQuery struct {
	Scope string // views.DashboardScopeAll, views.DashboardScopeMine, or an org handle
	Page  int    // 1-based; clamped by the builder
	Query string // filter text
	Sort  string // views.DashboardSortPush, DashboardSortName, or DashboardSortStars
	// View is views.DashboardViewRepos on a page with the view switch, so
	// every table link names its view; "" on a page without the switch.
	View string
	// PerPage is the page size the viewer's window fits (dashboardPageSize);
	// 0 means views.DashboardMinPageSize. It never goes in a URL.
	PerPage int
}

// dashboardFilterMaxLen caps the filter text so a pasted blob can't bloat
// every pager link on the page.
const dashboardFilterMaxLen = 100

func parseDashboardRepoQuery(v url.Values) dashboardRepoQuery {
	q := dashboardRepoQuery{
		Scope: strings.TrimSpace(v.Get("scope")),
		Page:  1,
		Query: strings.TrimSpace(v.Get("q")),
		Sort:  views.DashboardSortPush,
	}
	if q.Scope == "" {
		q.Scope = views.DashboardScopeAll
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil {
		q.Page = n
	}
	if len(q.Query) > dashboardFilterMaxLen {
		q.Query = q.Query[:dashboardFilterMaxLen]
	}
	if s := v.Get("sort"); s == views.DashboardSortName || s == views.DashboardSortStars {
		q.Sort = s
	}
	return q
}

// dashboardListURL renders q as a link to base, leaving defaults out so the
// canonical first page stays the bare namespace URL.
func dashboardListURL(base string, q dashboardRepoQuery) string {
	v := url.Values{}
	if q.Scope != "" && q.Scope != views.DashboardScopeAll {
		v.Set("scope", q.Scope)
	}
	if q.Page > 1 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	if q.Query != "" {
		v.Set("q", q.Query)
	}
	if q.Sort != "" && q.Sort != views.DashboardSortPush {
		v.Set("sort", q.Sort)
	}
	if q.View != "" {
		v.Set("view", q.View)
	}
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

// dashboardNamespace is one namespace the dashboard lists repos from: the
// viewer's personal namespace (scope "mine") or an org they belong to.
type dashboardNamespace struct {
	Handle string
	Scope  string // views.DashboardScopeMine for the personal namespace, else Handle
	Label  string // tab label: "Yours" or the org handle
	Role   string // "personal", or the viewer's org role
	Tint   int    // tint index for the namespace's initials square
	// AvatarURL is the owner's GitHub avatar, drawn over the initials; ""
	// leaves the initials.
	AvatarURL string
}

// dashboardNamespaces lists the viewer's personal namespace followed by every
// org namespace they belong to, by handle. An org qualifies when the viewer
// holds a stored membership there or created it: the same signal authz.CanRead
// uses, plus the importer stamp EnsureOrg records.
func (s *Server) dashboardNamespaces(ctx context.Context, viewer *users.User) []dashboardNamespace {
	if viewer == nil {
		return nil
	}
	out := []dashboardNamespace{{
		Handle:    viewer.Handle,
		Scope:     views.DashboardScopeMine,
		Label:     "Yours",
		Role:      "personal",
		AvatarURL: viewer.GitHubAvatarURL,
	}}
	var orgs []dashboardNamespace
	seen := map[string]bool{}
	add := func(handle string) {
		if handle == "" || seen[handle] || handle == viewer.Handle {
			return
		}
		seen[handle] = true
		role := viewer.OrgMemberships[handle]
		if role == "" {
			role = registry.OrgRoleMember
		}
		orgs = append(orgs, dashboardNamespace{Handle: handle, Scope: handle, Label: handle, Role: role, AvatarURL: s.orgAvatarURL(ctx, handle)})
	}
	for handle := range viewer.OrgMemberships {
		add(handle)
	}
	if s.opts.OrgNamespaces != nil {
		for _, o := range s.opts.OrgNamespaces.All(ctx) {
			if o.CreatedByULID == viewer.ULID {
				add(o.Handle)
			}
		}
	}
	sort.Slice(orgs, func(i, j int) bool { return orgs[i].Handle < orgs[j].Handle })
	for i := range orgs {
		orgs[i].Tint = i + 1
	}
	return append(out, orgs...)
}

// orgAvatarURL is an org namespace's stored GitHub avatar, "" when it has
// none.
func (s *Server) orgAvatarURL(ctx context.Context, handle string) string {
	if s.opts.OrgNamespaces == nil {
		return ""
	}
	if org, ok := s.opts.OrgNamespaces.ByHandle(ctx, handle); ok {
		return org.AvatarURL
	}
	return ""
}

// dashboardViewer is the identity the dashboard reads repos as. A site
// admin's powers are dropped: the dashboard is the viewer's own work, and an
// admin reading every repo on the server would both flood it and walk every
// repo on each page view.
func dashboardViewer(viewer *users.User) *users.User {
	if viewer == nil || !viewer.IsAdmin {
		return viewer
	}
	cp := *viewer
	cp.IsAdmin = false
	return &cp
}

// dashboardRepoEntry is one repo the table can list, with its namespace and
// last push time. Stars is the count the row shows (githubRepoStars). Facts
// are the repo's cached facts the push time came from, nil when they could
// not be read. Collaborator marks a repo outside the viewer's namespaces
// that grants them a role (or names them owner).
type dashboardRepoEntry struct {
	Rec          registry.Repo
	NS           dashboardNamespace
	LastPush     time.Time
	Stars        int
	Facts        *repoFacts
	Collaborator bool
}

// dashboardHomeRepos returns every repo the viewer works in, in the order
// of all (the caller passes a name-sorted list): the repos they can read
// (as themselves, without site-admin reach) in their own or member-org
// namespaces, plus repos elsewhere that name them owner or grant them a
// role (repo_grants, already on each record). Strangers' public repos are
// left out: the viewer holds no role there.
func dashboardHomeRepos(all []registry.Repo, viewer *users.User, namespaces []dashboardNamespace) []registry.Repo {
	home := map[string]bool{}
	for _, ns := range namespaces {
		home[ns.Handle] = true
	}
	reader := dashboardViewer(viewer)
	var out []registry.Repo
	for i := range all {
		rec := &all[i]
		if !authz.CanRead(reader, rec) {
			continue
		}
		if home[rec.Namespace] || rec.OwnerULID == viewer.ULID || rec.GrantRole(viewer.ULID) != "" {
			out = append(out, *rec)
		}
	}
	return out
}

// dashboardRepoEntries pairs each home repo with its namespace and cached
// last push time, and marks the ones viewer (nil for none) holds by grant
// outside their namespaces.
func (s *Server) dashboardRepoEntries(ctx context.Context, viewer *users.User, home []registry.Repo, namespaces []dashboardNamespace) []dashboardRepoEntry {
	byHandle := map[string]dashboardNamespace{}
	for _, ns := range namespaces {
		byHandle[ns.Handle] = ns
	}
	facts := s.loadRepoFactsAll(ctx, home)
	entries := make([]dashboardRepoEntry, 0, len(home))
	for _, rec := range home {
		e := dashboardRepoEntry{Rec: rec, NS: byHandle[rec.Namespace], Stars: githubRepoStars(rec.GitHubLink)}
		if e.NS.Handle == "" && viewer != nil {
			e.Collaborator = rec.OwnerULID == viewer.ULID || rec.GrantRole(viewer.ULID) != ""
		}
		if f := facts[rec.QualifiedName()]; f != nil {
			e.LastPush, e.Facts = f.LastPush, f
		}
		entries = append(entries, e)
	}
	return entries
}

// resolveDashboardScope maps a requested scope onto one of the viewer's
// namespaces. It accepts the viewer's own handle as a spelling of "mine";
// anything that names no namespace of theirs falls back to All. The second
// result is the namespace handle the scope selects ("" for All).
func resolveDashboardScope(scope string, namespaces []dashboardNamespace) (string, string) {
	for _, ns := range namespaces {
		if scope == ns.Scope || scope == ns.Handle {
			return ns.Scope, ns.Handle
		}
	}
	return views.DashboardScopeAll, ""
}

// buildDashboardRepoList renders one page of the repo table: it validates the
// scope against the viewer's namespaces, applies the filter and sort, clamps
// the page, and builds every tab and pager link. Tab counts ignore the
// filter so they always describe the whole namespace.
func buildDashboardRepoList(base string, namespaces []dashboardNamespace, entries []dashboardRepoEntry, q dashboardRepoQuery, now time.Time) views.DashboardRepoList {
	var scopeHandle string
	q.Scope, scopeHandle = resolveDashboardScope(q.Scope, namespaces)
	if q.Sort != views.DashboardSortName && q.Sort != views.DashboardSortStars {
		q.Sort = views.DashboardSortPush
	}

	counts := map[string]int{}
	for _, e := range entries {
		counts[e.Rec.Namespace]++
	}
	tabs := make([]views.DashboardScopeTab, 0, len(namespaces)+1)
	allTab := q
	allTab.Scope, allTab.Page = views.DashboardScopeAll, 1
	tabs = append(tabs, views.DashboardScopeTab{
		Scope:  views.DashboardScopeAll,
		Label:  "All",
		Count:  len(entries),
		URL:    dashboardListURL(base, allTab),
		Active: q.Scope == views.DashboardScopeAll,
	})
	for _, ns := range namespaces {
		tq := q
		tq.Scope, tq.Page = ns.Scope, 1
		tabs = append(tabs, views.DashboardScopeTab{
			Scope:     ns.Scope,
			Label:     ns.Label,
			Count:     counts[ns.Handle],
			URL:       dashboardListURL(base, tq),
			Active:    q.Scope == ns.Scope,
			Handle:    ns.Handle,
			Tint:      ns.Tint,
			AvatarURL: ns.AvatarURL,
		})
	}

	needle := strings.ToLower(q.Query)
	matched := make([]dashboardRepoEntry, 0, len(entries))
	for _, e := range entries {
		if scopeHandle != "" && e.Rec.Namespace != scopeHandle {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(e.Rec.QualifiedName()), needle) {
			continue
		}
		matched = append(matched, e)
	}
	// Most stars breaks ties by last push, so the unstarred majority keeps
	// the default order below the starred repos.
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if q.Sort == views.DashboardSortStars && a.Stars != b.Stars {
			return a.Stars > b.Stars
		}
		if q.Sort != views.DashboardSortName && !a.LastPush.Equal(b.LastPush) {
			return a.LastPush.After(b.LastPush)
		}
		return a.Rec.QualifiedName() < b.Rec.QualifiedName()
	})

	total := len(matched)
	size := pageSizeOr(q.PerPage)
	totalPages := max(1, (total+size-1)/size)
	q.Page = min(max(q.Page, 1), totalPages)
	start := (q.Page - 1) * size
	end := min(start+size, total)

	out := views.DashboardRepoList{
		BaseURL:    base,
		Scope:      q.Scope,
		Query:      q.Query,
		Sort:       q.Sort,
		Tabs:       tabs,
		RepoCount:  len(entries),
		Page:       q.Page,
		PageSize:   size,
		TotalPages: totalPages,
		Total:      total,
		Pages:      dashboardPageLinks(base, q, totalPages),
	}
	if total > 0 {
		out.From, out.To = start+1, end
	}
	if q.Page > 1 {
		pq := q
		pq.Page--
		out.PrevURL = dashboardListURL(base, pq)
	}
	if q.Page < totalPages {
		nq := q
		nq.Page++
		out.NextURL = dashboardListURL(base, nq)
	}
	for _, e := range matched[start:end] {
		out.Rows = append(out.Rows, dashboardRepoRow(e, now))
	}
	switch {
	case len(entries) == 0:
		out.EmptyMessage = "No repositories yet. Create one with gs repo create."
	case total == 0 && q.Query != "":
		out.EmptyMessage = "No repositories match \"" + q.Query + "\"."
	case total == 0:
		out.EmptyMessage = "No repositories here yet."
	}
	return out
}

// dashboardRepoRow is e's row in the repo table, before its stack chips
// and checks (dashboardTableStacks).
func dashboardRepoRow(e dashboardRepoEntry, now time.Time) views.DashboardRepoRow {
	row := views.DashboardRepoRow{
		// A repo outside the viewer's namespaces either grants them a
		// role or is one they have a lane on (contributedRepos).
		Collaborator: e.Collaborator,
		Contributor:  e.NS.Handle == "" && !e.Collaborator,
		Namespace:    e.Rec.Namespace,
		Name:         e.Rec.Name,
		URL:          "/" + e.Rec.Namespace + "/" + e.Rec.Name,
		Visibility:   string(e.Rec.Visibility),
		Archived:     e.Rec.Archived(),
		GitHubURL:    githubRepoWebURL(e.Rec.GitHubLink),
		GitHubStars:  e.Stars,
		Tint:         e.NS.Tint,
		AvatarURL:    e.NS.AvatarURL,
		IconURL:      views.RepoIconURL(e.Rec.Namespace, e.Rec.Name, e.Rec.IconVersion),
	}
	if !e.LastPush.IsZero() {
		row.LastPush = agoLabel(e.LastPush, now)
		row.LastPushTitle = e.LastPush.UTC().Format("2006-01-02 15:04 UTC")
	}
	return row
}

// dashboardPagerWindow is how many page numbers the pager shows on each side
// of the current page before collapsing the rest into gaps.
const dashboardPagerWindow = 1

// dashboardPageLinks numbers the repo table's pager (pagerLinks).
func dashboardPageLinks(base string, q dashboardRepoQuery, totalPages int) []views.DashboardPageLink {
	return pagerLinks(q.Page, totalPages, func(n int) string {
		pq := q
		pq.Page = n
		return dashboardListURL(base, pq)
	})
}

// pagerLinks numbers a table pager: every page when there are few, else the
// first and last pages, the current page and its neighbors, and a gap for
// each collapsed run. urlFor links page n.
func pagerLinks(page, totalPages int, urlFor func(n int) string) []views.DashboardPageLink {
	if totalPages <= 1 {
		return nil
	}
	show := func(n int) bool {
		if totalPages <= 7 {
			return true
		}
		return n == 1 || n == totalPages || (n >= page-dashboardPagerWindow && n <= page+dashboardPagerWindow)
	}
	var out []views.DashboardPageLink
	for n := 1; n <= totalPages; n++ {
		if !show(n) {
			if len(out) > 0 && !out[len(out)-1].Gap {
				out = append(out, views.DashboardPageLink{Gap: true})
			}
			continue
		}
		out = append(out, views.DashboardPageLink{Num: n, URL: urlFor(n), Current: n == page})
	}
	return out
}

// agoLabel renders a compact relative age ("just now", "12m ago", "3h ago",
// "2d ago", "3w ago", "2mo ago", "1y ago").
func agoLabel(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h ago"
	case d < 14*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + "d ago"
	case d < 60*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/(24*7))) + "w ago"
	case d < 365*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/(24*30))) + "mo ago"
	default:
		return strconv.Itoa(int(d.Hours()/(24*365))) + "y ago"
	}
}

// dashboardRepoList assembles the repo table for the viewer's own home,
// stack chips included.
func (s *Server) dashboardRepoList(ctx context.Context, viewer *users.User, all []registry.Repo, q dashboardRepoQuery) views.DashboardRepoList {
	namespaces := s.dashboardNamespaces(ctx, viewer)
	home := dashboardWorkRepos(all, viewer, namespaces, s.contributedRepos(ctx, all, viewer))
	entries := s.dashboardRepoEntries(ctx, viewer, home, namespaces)
	list := buildDashboardRepoList("/"+url.PathEscape(viewer.Handle), namespaces, entries, q, time.Now())
	s.dashboardTableStacks(ctx, viewer, &list, home)
	liveDashboardRepos(&list)
	return list
}

// liveDashboardRepos makes the viewer's own repo table follow its rows
// live (dashboard-live.js): their base branches' checks, and the stacks
// their chips show. The demo's table, and an org home's, stay static.
func liveDashboardRepos(list *views.DashboardRepoList) {
	list.LiveURL, list.RowsURL = views.DashboardEventsURL, views.DashboardRepoRowsPath
}
