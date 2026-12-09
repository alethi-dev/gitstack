package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// An org namespace home (/{org}) in the dashboard layout. Access is the
// classic namespace page's: the repos listed are the ones the viewer (or a
// logged-out visitor) can read under the same rules, and only org managers
// get the GitHub import/create buttons. Members also get their queue,
// limited to the org's repos.

// orgHomeParams is what handleNamespaceHome resolved for an org home.
type orgHomeParams struct {
	Owner  namespace.Owner
	Viewer *users.User // nil for a logged-out visitor
	CSRF   string
	// Repos are the org's repos the viewer can read, name-sorted.
	Repos []registry.Repo
	// CanManage is set for org owners/admins and site admins: they may
	// create repos in the org.
	CanManage        bool
	GitHubOwner      string
	ConnectGitHubURL string
	SettingsURL      string
}

// orgHomeNamespace is the org as one of the viewer's dashboard namespaces
// (their role and tint), or, for a non-member, a stand-in with no role.
func (s *Server) orgHomeNamespace(ctx context.Context, viewer *users.User, org string) (dashboardNamespace, bool) {
	for _, ns := range s.dashboardNamespaces(ctx, viewer) {
		if ns.Handle == org && ns.Scope != views.DashboardScopeMine {
			return ns, true
		}
	}
	return dashboardNamespace{Handle: org, Scope: org, Label: org, Tint: 1, AvatarURL: s.orgAvatarURL(ctx, org)}, false
}

// buildOrgRepoList is the org home's repo table: the dashboard table over one
// namespace, so no scope tabs and no scope in its links.
func buildOrgRepoList(base string, org dashboardNamespace, entries []dashboardRepoEntry, q dashboardRepoQuery, canManage bool, now time.Time) views.DashboardRepoList {
	q.Scope = views.DashboardScopeAll
	list := buildDashboardRepoList(base, []dashboardNamespace{org}, entries, q, now)
	list.Tabs = nil
	if len(entries) == 0 && !canManage {
		list.EmptyMessage = "No repositories visible."
	}
	return list
}

// orgRepoList assembles an org home's repo table page for viewer.
func (s *Server) orgRepoList(ctx context.Context, org dashboardNamespace, repos []registry.Repo, q dashboardRepoQuery, canManage bool) views.DashboardRepoList {
	entries := s.dashboardRepoEntries(ctx, nil, repos, []dashboardNamespace{org})
	return buildOrgRepoList("/"+url.PathEscape(org.Handle), org, entries, q, canManage, time.Now())
}

// serveOrgHome renders an org home, or the fragment an htmx navigation on
// it asks for (the same targets as the dashboard). Members get the view
// switch and the Reviews view of their stacks in the org's repos; everyone
// else gets the repo table alone.
func (s *Server) serveOrgHome(w http.ResponseWriter, r *http.Request, p orgHomeParams) {
	ctx := r.Context()
	now := time.Now()
	ns := p.Owner.Handle
	base := "/" + url.PathEscape(ns)
	org, member := s.orgHomeNamespace(ctx, p.Viewer, ns)
	q := parseDashboardRepoQuery(r.URL.Query())
	q.PerPage = dashboardPageSize(r, views.DashboardRepoRowPx)
	if member {
		q.View = views.DashboardViewRepos
	}
	list := s.orgRepoList(ctx, org, p.Repos, q, p.CanManage)

	w.Header().Add("Vary", "HX-Request, HX-Target")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	target := dashboardTarget(r)
	if target == dashboardReposTarget {
		s.dashboardTableStacks(ctx, p.Viewer, &list, p.Repos)
		_ = views.DashboardReposFragment(list).Render(ctx, w)
		return
	}
	view := views.DashboardViewRepos
	if member {
		view = dashboardViewOf(r)
	}

	// A member's queue walks the org repos they work in; the table's chips
	// come out of the same evaluation, plus the visible rows it misses (a
	// site admin reads repos outside their own queue).
	var queueRepos []registry.Repo
	if member {
		queueRepos = dashboardHomeRepos(p.Repos, p.Viewer, []dashboardNamespace{org})
	}
	inQueue := map[string]bool{}
	evalRepos := append([]registry.Repo(nil), queueRepos...)
	for _, rec := range queueRepos {
		inQueue[rec.QualifiedName()] = true
	}
	for _, rec := range dashboardPageRepos(list, p.Repos) {
		if !inQueue[rec.QualifiedName()] {
			evalRepos = append(evalRepos, rec)
		}
	}
	ev := s.evaluateDashboard(ctx, p.Viewer, evalRepos)
	attachDashboardStackChips(ctx, &list, ev)
	s.dashboardTableChecks(ctx, &list, p.Repos)
	table := views.DashboardTable{View: views.DashboardViewRepos, Repos: list}
	if member {
		var items []queueItem
		for _, it := range ev.Queue {
			if inQueue[it.Repo.QualifiedName()] {
				items = append(items, it)
			}
		}
		stacks := map[string][]stackView{}
		for name, sv := range ev.Stacks {
			if inQueue[name] {
				stacks[name] = sv
			}
		}
		var landed map[string][]landedStack
		if target == dashboardReviewsTarget || view == views.DashboardViewReviews {
			landed = s.loadDashboardLanded(ctx, queueRepos, now)
		}
		rq := parseDashboardReviewQuery(r.URL.Query())
		rq.PerPage = dashboardPageSize(r, views.DashboardReviewRowPx)
		table.Reviews = buildDashboardReviewList(base, dashboardReviewEntries(p.Viewer.ULID, items, stacks, landed, queueRepos),
			rq, map[string]dashboardNamespace{ns: org}, s.evalHandles(r.Context(), ev), now)
		if target == dashboardReviewsTarget {
			writeDashboardReviews(w, r, table.Reviews)
			return
		}
		table.View = view
		table.Switch = dashboardSwitch(base, view, list, table.Reviews)
	}
	if target == dashboardTableTarget {
		writeDashboardTable(w, r, table)
		return
	}

	data := views.OrgHomePageData{
		CSRF:        p.CSRF,
		Handle:      ns,
		DisplayName: p.Owner.DisplayName,
		AvatarURL:   p.Owner.AvatarURL,
		Table:       table,
		SettingsURL: p.SettingsURL,
	}
	if member {
		data.Role = org.Role
	}
	if !member {
		data.ConnectGitHubURL = p.ConnectGitHubURL
	}
	// GitHub lists the org's installation to its members, and only admins
	// of the GitHub org join on their own, so a member who connected GitHub
	// and is still not one here waits for an org owner to add them.
	if !member && p.Viewer != nil && !p.Viewer.IsAdmin && p.Owner.InstallationID != 0 &&
		slices.Contains(p.Viewer.GitHubInstallations, p.Owner.InstallationID) {
		data.AskOwnerToAdd = true
	}
	// Membership is shown to the people the org settings page already
	// shows it to, plus plain members; outsiders and logged-out visitors
	// don't learn who belongs to the org.
	if orgMembersVisible(p.Viewer, ns) {
		all := s.orgMemberEntries(ctx, ns, p.Viewer)
		for _, m := range all[:min(len(all), orgHomeMembersCap)] {
			data.Members = append(data.Members, views.OrgHomeMember{Handle: m.Handle, AvatarURL: m.AvatarURL, You: m.You})
		}
		data.MemberCount = len(all)
		data.MembersURL = views.OrgMembersURL(ns)
	}
	if p.CanManage && s.githubAppOn() {
		data.CanImportGitHub = true
		data.GitHubImport = views.ReposPageGitHubImport{
			Action:     namespaceGitHubImportAction(ns),
			InstallURL: githubInstallBackURL(ns),
			Popover:    true,
		}
	}
	if p.CanManage && s.canCreateRepoCard() {
		data.CanCreateGitHub = true
		data.GitHubCreate = views.ReposPageGitHubCreate{
			Action:      namespaceGitHubCreateAction(ns),
			GitHubOwner: p.GitHubOwner,
			Visibility:  string(registry.VisibilityPrivate),
			PlainFirst:  p.Viewer.GitHubUnconnected(),
			Popover:     true,
		}
		s.withPlainCreate(ns, &data.GitHubCreate, false)
	}
	names := make([]string, len(p.Repos))
	for i, rec := range p.Repos {
		names[i] = rec.Name
	}
	data.ReadOnlyBanner, data.GraceBanner = s.billingBanners(ctx, p.Viewer, ns, s.namespaceExportCommand(r, ns), names)
	_ = views.OrgHome(data).Render(ctx, w)
}

// orgHomeMembersCap is how many members the org home's Members panel
// lists; "See all" opens the members page.
const orgHomeMembersCap = 10

// orgHomeFirstPage is an org home's table reset to its default view, for
// out-of-band refreshes after a repo is imported or created there.
func (s *Server) orgHomeFirstPage(r *http.Request, viewer *users.User, ns string) views.DashboardRepoList {
	ctx := r.Context()
	repos := readableNamespaceRepos(s.sortedHydratedRepos(ctx), ns, viewer)
	org, member := s.orgHomeNamespace(ctx, viewer, ns)
	q := dashboardRepoQuery{Scope: views.DashboardScopeAll, Page: 1, Sort: views.DashboardSortPush, PerPage: dashboardPageSize(r, views.DashboardRepoRowPx)}
	if member {
		q.View = views.DashboardViewRepos
	}
	list := s.orgRepoList(ctx, org, repos, q, true)
	s.dashboardTableStacks(ctx, viewer, &list, repos)
	return list
}
