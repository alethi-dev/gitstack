package server

import (
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Element ids htmx navigations swap on the dashboard. A request aimed at one
// gets only that fragment; every other request to the URL gets the full
// page. Repo table navigations (scope tabs, the pager, the filter, the sort)
// target the repo table; Reviews navigations target the reviews region; the
// view switch targets the whole table section.
const (
	dashboardReposTarget   = "dashboard-repos"
	dashboardReviewsTarget = views.DashboardReviewsTarget
	dashboardTableTarget   = views.DashboardTableTarget
)

// serveDashboard renders the viewer's own namespace home. all is every repo
// on the server, name-sorted and hydrated. With demo, viewer is the demo
// user and the page is the demo's home, shown to every visitor: its
// queue and repos are the demo user's, its controls inert, and it leaves
// the real visitor's queue badge and billing alone.
func (s *Server) serveDashboard(w http.ResponseWriter, r *http.Request, viewer *users.User, csrf string, owner namespace.Owner, all []registry.Repo, demo bool) {
	ctx := r.Context()
	now := time.Now()
	base := "/" + url.PathEscape(viewer.Handle)
	namespaces := s.dashboardNamespaces(ctx, viewer)
	contributed := s.contributedRepos(ctx, all, viewer)
	home := withContributed(all, dashboardHomeRepos(all, viewer, namespaces), contributed)
	entries := s.dashboardRepoEntries(ctx, home, namespaces)
	q := parseDashboardRepoQuery(r.URL.Query())
	q.View = views.DashboardViewRepos
	q.PerPage = dashboardPageSize(r, views.DashboardRepoRowPx)
	list := buildDashboardRepoList(base, namespaces, entries, q, now)
	if !demo {
		liveDashboardRepos(&list)
	}

	// The same URL serves the full page and its fragments; keep caches
	// (and the back button) from handing one out for another.
	w.Header().Add("Vary", "HX-Request, HX-Target")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	target := dashboardTarget(r)
	if target == dashboardReposTarget {
		// A table page only needs its own rows' stacks, not the whole queue.
		s.dashboardTableStacks(ctx, viewer, &list, home)
		_ = views.DashboardReposFragment(list).Render(ctx, w)
		return
	}
	view := dashboardViewOf(r)

	// The queue walks every repo the viewer works in; the Reviews view and
	// the table's chips come out of the same evaluation.
	queueRepos := dashboardWorkRepos(all, viewer, namespaces, contributed)
	ev := s.evaluateDashboard(ctx, viewer, queueRepos)
	// The top bar's queue badge counts the same queue: hand it this
	// evaluation rather than letting the bar fetch its own.
	if !demo {
		ctx = views.WithNavQueueCount(ctx, s.rememberQueue(ctx, viewer, ev.Queue).count())
	}
	attachDashboardStackChips(ctx, &list, ev)
	s.dashboardTableChecks(ctx, &list, home)
	marks := map[string]dashboardNamespace{}
	for _, ns := range namespaces {
		marks[ns.Handle] = ns
	}
	// Recent landings only show in the Reviews view (its Landed chip).
	var landed map[string][]landedStack
	if target == dashboardReviewsTarget || view == views.DashboardViewReviews {
		landed = s.loadDashboardLanded(ctx, queueRepos, now)
	}
	rq := parseDashboardReviewQuery(r.URL.Query())
	rq.PerPage = dashboardPageSize(r, views.DashboardReviewRowPx)
	reviews := buildDashboardReviewList(base, dashboardReviewEntries(viewer.ULID, ev.Queue, ev.Stacks, landed, queueRepos),
		rq, marks, s.evalHandles(r.Context(), ev), now)
	if !demo {
		// The viewer's own home follows its rows' checks live
		// (dashboard-live.js); the demo's is static.
		reviews.LiveURL, reviews.RowsURL = views.DashboardEventsURL, views.DashboardReviewRowsPath
	}
	if target == dashboardReviewsTarget {
		writeDashboardReviews(w, r, reviews)
		return
	}
	table := views.DashboardTable{
		View: view, Switch: dashboardSwitch(base, view, list, reviews), Repos: list, Reviews: reviews,
	}
	if target == dashboardTableTarget {
		writeDashboardTable(w, r, table)
		return
	}
	counts := map[string]int{}
	for _, e := range entries {
		counts[e.Rec.Namespace]++
	}
	var orgs []views.DashboardOrg
	for _, ns := range namespaces[1:] {
		orgs = append(orgs, views.DashboardOrg{Handle: ns.Handle, Role: ns.Role, RepoCount: counts[ns.Handle], Tint: ns.Tint, AvatarURL: ns.AvatarURL})
	}
	gitHubOwner := viewer.GitHubLogin
	// Listing installable GitHub orgs for the org creator hits GitHub, so it
	// runs lazily when the viewer opens the creator (GET orgCreateFormAction),
	// keeping the home render free of a GitHub round-trip.
	canCreateOrg := s.githubAppOn() && !demo
	canGitHub := s.githubAppOn() || demo
	// The demo shows its (empty) Organizations card too, so its side column
	// sits level with the table beside it.
	data := views.DashboardPageData{
		CSRF:              csrf,
		Handle:            viewer.Handle,
		DisplayName:       owner.DisplayName,
		AvatarURL:         owner.AvatarURL,
		Table:             table,
		Orgs:              orgs,
		ShowOrganizations: canCreateOrg || len(orgs) > 0 || demo,
		CanCreateOrg:      canCreateOrg,
		DemoMode:          demo,
		CanImportGitHub:   canGitHub,
		GitHubImport: views.ReposPageGitHubImport{
			Action:     namespaceGitHubImportAction(viewer.Handle),
			InstallURL: githubInstallBackURL(viewer.Handle),
			Popover:    true,
		},
		CanCreateGitHub: canGitHub || s.canCreateRepoCard(),
		GitHubCreate: views.ReposPageGitHubCreate{
			Action:        namespaceGitHubCreateAction(viewer.Handle),
			GitHubOwner:   gitHubOwner,
			Visibility:    string(registry.VisibilityPrivate),
			OwnerOptional: viewer.GitHubUnconnected(),
			PlainFirst:    viewer.GitHubUnconnected(),
			Popover:       true,
		},
	}
	s.withPlainCreate(viewer.Handle, &data.GitHubCreate, demo)
	if canCreateOrg {
		data.OrgCreate = views.ReposPageOrgCreate{Action: orgCreateAction(), LoadURL: orgCreateFormAction()}
	}
	if s.opts.Pins != nil {
		pinned := s.ownerPinnedSection(ctx, viewer.Handle, entries, ev.Stacks, demo, now)
		data.Pinned = &pinned
	}
	if demo {
		_ = views.Dashboard(data).Render(ctx, w)
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Rec.Namespace == viewer.Handle {
			names = append(names, e.Rec.Name)
		}
	}
	data.ReadOnlyBanner, data.GraceBanner = s.billingBanners(ctx, viewer, viewer.Handle, s.namespaceExportCommand(r, viewer.Handle), names)
	data.Contributions = s.contributionChart(r, viewer, viewer, all)
	_ = views.Dashboard(data).Render(ctx, w)
}

// githubCardsAsPopovers reports whether a GitHub import/create form was
// posted from a page in the dashboard layout, where its card renders as a
// header popover: the viewer's own home or an org home. The demo namespace
// and other users' homes keep the classic aside cards.
func (s *Server) githubCardsAsPopovers(r *http.Request) bool {
	viewer, _, ok := s.currentUser(r)
	ns := chi.URLParam(r, "ns")
	if !ok || viewer == nil || demoseed.IsDemoNamespace(ns) {
		return false
	}
	if ns == viewer.Handle {
		return true
	}
	_, isOrg := s.opts.OrgNamespaces.ByHandle(r.Context(), ns)
	return isOrg
}

// githubCardsTable is the repo table a popover's success response refreshes
// out-of-band: the viewer's dashboard, or the org home the form was posted
// from.
func (s *Server) githubCardsTable(r *http.Request, viewer *users.User) views.DashboardRepoList {
	if ns := chi.URLParam(r, "ns"); ns != viewer.Handle {
		return s.orgHomeFirstPage(r, viewer, ns)
	}
	return s.dashboardFirstPage(r, viewer)
}

// dashboardFirstPage is the viewer's dashboard table reset to its default
// view, for out-of-band refreshes after a repo is imported or created.
func (s *Server) dashboardFirstPage(r *http.Request, viewer *users.User) views.DashboardRepoList {
	all := s.sortedHydratedRepos(r.Context())
	return s.dashboardRepoList(r.Context(), viewer, all, dashboardRepoQuery{
		Scope: views.DashboardScopeAll, Page: 1, Sort: views.DashboardSortPush, View: views.DashboardViewRepos,
		PerPage: dashboardPageSize(r, views.DashboardRepoRowPx),
	})
}
