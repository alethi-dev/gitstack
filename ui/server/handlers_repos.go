package server

import (
	"context"
	"net/http"
	"net/url"
	"sort"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleRepos keeps the historical /dashboard URL alive for bookmarks and
// typed URLs. It has no page of its own: a signed-in caller goes to their
// canonical namespace page, and everyone else goes to the marketing root.
//
// The hop terminates in one step: httpapi's root handler only redirects when
// there is a user in context, so an anonymous / is served the homepage
// rather than bouncing back here.
//
// Authentication is checked here directly (cookie session lookup)
// rather than relying on the server-package auth middleware: in
// production both run on the same router, but the testutil chi
// router has no middleware. Doing the check inline keeps the
// handler self-contained and identically-behaved under both.
func (s *Server) handleRepos(w http.ResponseWriter, r *http.Request) {
	if user, _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/"+url.PathEscape(user.Handle), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// handleNamespaceHome renders /<handle>, the canonical product home for a
// user or org namespace. Anonymous callers see public repos; signed-in
// callers see every repo in that namespace they can read. The viewer's own
// home is their dashboard and org homes share its layout (serveOrgHome);
// other users' homes and the demo namespace render the classic page.
func (s *Server) handleNamespaceHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := chi.URLParam(r, "ns")
	if err := registry.ValidateNamespace(ns); err != nil {
		// "/Alice" is "/alice": namespaces are lowercase.
		if target, ok := s.canonicalNamespaceURL(r); ok {
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
		s.renderNotFound(w, r)
		return
	}
	nsOwner, ok := namespace.Resolve(ctx, s.opts.Users, s.opts.OrgNamespaces, ns)
	if !ok {
		s.renderNotFound(w, r)
		return
	}
	// Every variant of the page below (dashboard, org home, profile) shares
	// these: a description and the account's own share card (og_cards.go).
	ctx = views.WithPageDescription(ctx, namespaceDescription(nsOwner.Handle))
	if _, carded := s.cardNamespace(ctx, nsOwner.Handle); carded {
		ctx = views.WithPageImage(ctx, namespaceCardPath(nsOwner.Handle))
	}
	r = r.WithContext(ctx)
	viewer, csrf, _ := s.currentUser(r)

	all := s.sortedHydratedRepos(ctx)
	isOwnerView := viewer != nil && nsOwner.Kind == namespace.KindUser && viewer.ULID == nsOwner.UserULID
	// Org owners/admins (and site admins) manage an org namespace's repos, so
	// they see the same import/create panels a user sees on their own home. The
	// role resolution mirrors orgSettingsAccess (site admin acts as owner).
	isOrgManagerView := viewer != nil && nsOwner.Kind == namespace.KindOrg &&
		(viewer.IsAdmin ||
			viewer.OrgMemberships[ns] == registry.OrgRoleOwner ||
			viewer.OrgMemberships[ns] == registry.OrgRoleAdmin)
	// The demo namespace surfaces the import/create panels to everyone (even
	// anonymous visitors) so the product tour has something to spotlight. In
	// DemoMode the panels render inert (forced open, submit disabled). Only
	// the seeded demo account's home is the demo: its dashboard is shown to
	// every visitor, so a real account that holds the handle never is.
	demoMode := nsOwner.Kind == namespace.KindUser && demoseed.IsDemoAccount(ns, nsOwner.UserULID)
	// The viewer's own home is their dashboard.
	if isOwnerView && !demoMode {
		s.serveDashboard(w, r, viewer, csrf, nsOwner, all, false)
		return
	}
	// The demo namespace is the demo user's dashboard, shown to every
	// visitor as if they were that user: the product tour starts from its
	// queue. Its controls are inert.
	if demoMode {
		if demoUser, ok := s.opts.Users.ByULID(ctx, nsOwner.UserULID); ok {
			r = r.WithContext(views.WithPageDescription(ctx, demoNamespaceDescription))
			s.serveDashboard(w, r, demoUser, csrf, nsOwner, all, true)
			return
		}
	}
	repoRows := readableNamespaceRepos(all, ns, viewer)
	gitHubOwner := ""
	if viewer != nil {
		gitHubOwner = viewer.GitHubLogin
	}
	// On an org page, default the create/import forms to the org's GitHub
	// owner: imports are restricted to that owner, and repo creation targets
	// the org account.
	if isOrgManagerView {
		if org, found := s.opts.OrgNamespaces.ByHandle(ctx, ns); found {
			gitHubOwner = org.GitHubOwner
		}
	}
	// Connecting GitHub only helps a viewer who hasn't yet: one with a
	// user-to-server token already has what the link would get them.
	// serveOrgHome shows it only to non-members.
	connectGitHubURL := ""
	if nsOwner.Kind == namespace.KindOrg && viewer != nil && viewer.GitHubAppAccessToken == "" && s.githubAppOn() {
		connectGitHubURL = "/github/app/user/start?next=" + url.QueryEscape("/"+ns)
	}
	// Org owners/admins (and site admins) get a link to the org settings page
	// so member/seat/plan management is reachable from the org's home.
	orgSettingsURL := ""
	if nsOwner.Kind == namespace.KindOrg && viewer != nil {
		role := viewer.OrgMemberships[ns]
		if viewer.IsAdmin || role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin {
			orgSettingsURL = "/" + url.PathEscape(ns) + "/-/settings"
		}
	}
	// Org homes share the dashboard's layout.
	if nsOwner.Kind == namespace.KindOrg {
		s.serveOrgHome(w, r, orgHomeParams{
			Owner:            nsOwner,
			Viewer:           viewer,
			CSRF:             csrf,
			Repos:            repoRows,
			CanManage:        isOrgManagerView,
			GitHubOwner:      gitHubOwner,
			ConnectGitHubURL: connectGitHubURL,
			SettingsURL:      orgSettingsURL,
		})
		return
	}
	sectionTitle, emptyMessage := namespaceRepoListCopy(isOwnerView || isOrgManagerView || (viewer != nil && viewer.IsAdmin))
	items := s.repoPageItems(ctx, repoRows)
	canImportGitHub := ((isOwnerView || isOrgManagerView) && s.githubAppOn()) || demoMode
	canCreateGitHub := ((isOwnerView || isOrgManagerView) && s.canCreateRepoCard()) || demoMode
	gitHubCreate := views.ReposPageGitHubCreate{
		Action:        namespaceGitHubCreateAction(ns),
		GitHubOwner:   gitHubOwner,
		Visibility:    string(registry.VisibilityPrivate),
		OwnerOptional: gitHubOwner == "" && viewer.GitHubUnconnected(),
		PlainFirst:    viewer.GitHubUnconnected(),
	}
	s.withPlainCreate(ns, &gitHubCreate, demoMode)
	gitHubImport := views.ReposPageGitHubImport{
		Action:     namespaceGitHubImportAction(ns),
		InstallURL: githubInstallBackURL(ns),
	}
	readOnlyBanner, graceBanner := s.billingBanners(ctx, viewer, ns, s.namespaceExportCommand(r, ns), reposPageItemNames(items))
	data := views.ReposPageData{
		Namespace:        namespaceView(nsOwner, len(items)),
		Items:            items,
		SectionTitle:     sectionTitle,
		EmptyMessage:     emptyMessage,
		CanCreateGitHub:  canCreateGitHub,
		GitHubCreate:     gitHubCreate,
		CanImportGitHub:  canImportGitHub,
		GitHubImport:     gitHubImport,
		CSRF:             csrf,
		DemoMode:         demoMode,
		ConnectGitHubURL: connectGitHubURL,
		OrgSettingsURL:   orgSettingsURL,
		ReadOnlyBanner:   readOnlyBanner,
		GraceBanner:      graceBanner,
	}
	// Another user's home shows their contribution chart (orgs returned
	// above; the demo has none).
	if nsOwner.Kind == namespace.KindUser && !demoMode {
		if owner, ok := s.opts.Users.ByULID(ctx, nsOwner.UserULID); ok {
			data.Contributions = s.contributionChart(r, owner, viewer, all)
			data.Pinned = s.visitorPinnedTiles(ctx, owner, viewer, all)
		}
	}
	s.renderReposPage(w, r, data)
}

// namespaceExportCommand is the read-only banner's "export your repos"
// command for ns.
func (s *Server) namespaceExportCommand(r *http.Request, ns string) string {
	exportBase, err := s.absoluteURL(r, "")
	if err != nil {
		// No configured public URL and a non-local host: fall back to the
		// request host, the same basis the repo page uses for its clone
		// command. This is copyable guidance text, not a redirect target,
		// so trusting r.Host here harms only the viewer who copies it.
		scheme := "http"
		if isSecureRequest(r) {
			scheme = "https"
		}
		exportBase = scheme + "://" + r.Host
	}
	return exportMirrorCommand(exportBase, ns, "")
}

// reposPageItemNames extracts the repo names already loaded for the
// namespace home's repo list, so the read-only banner's export disclosure
// can hint at real repo names next to its "<repo>" placeholder command
// without issuing a new query (#187).
func reposPageItemNames(items []views.ReposPageItem) []string {
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.Name
	}
	return names
}

func (s *Server) renderReposPage(w http.ResponseWriter, r *http.Request, data views.ReposPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.Repos(data).Render(r.Context(), w)
}

func (s *Server) sortedHydratedRepos(ctx context.Context) []registry.Repo {
	all := s.opts.Repos.List(ctx)
	sort.Slice(all, func(i, j int) bool {
		return all[i].QualifiedName() < all[j].QualifiedName()
	})
	return all
}

func (s *Server) repoPageItems(ctx context.Context, repos []registry.Repo) []views.ReposPageItem {
	items := make([]views.ReposPageItem, 0, len(repos))
	for i := range repos {
		rec := &repos[i]
		summary := s.openReviewsByBranch(ctx, rec)
		total := 0
		branches := make([]views.ReposPageBranch, 0, len(summary))
		for _, br := range summary {
			total += br.ReviewCount
			label := views.StackLabel(ctx, br.Branch)
			branches = append(branches, views.ReposPageBranch{
				Branch:      label,
				URL:         stackPageURL(rec.Namespace, rec.Name, br.Branch, label),
				ReviewCount: br.ReviewCount,
			})
		}
		items = append(items, views.ReposPageItem{
			Name:            rec.Name,
			URL:             "/" + rec.Namespace + "/" + rec.Name,
			Visibility:      string(rec.Visibility),
			Archived:        rec.Archived(),
			OpenReviewCount: total,
			OpenByBranch:    branches,
			GitHubURL:       githubRepoWebURL(rec.GitHubLink),
			GitHubStars:     githubRepoStars(rec.GitHubLink),
		})
	}
	return items
}

// githubRepoWebURL returns the linked GitHub repository's web URL for a synced
// repo, or "" when the repo has no active GitHub link. Configured() gates on a
// live link (owner, repo, and installation), matching the "synced with GitHub"
// meaning the repo-row indicator conveys.
func githubRepoWebURL(link registry.GitHubLink) string {
	if !link.Configured() {
		return ""
	}
	return "https://github.com/" + link.Owner + "/" + link.Repo
}

// githubRepoStars returns the star count to show for a synced repo: the
// linked GitHub repository's, when GitHub lists it as public, else 0.
// Stars on a private repository come only from its collaborators.
func githubRepoStars(link registry.GitHubLink) int {
	if !link.Configured() || !link.Public {
		return 0
	}
	return link.Stars
}

// branchSummary is the per-branch row used to feed views.ReposPageBranch.
type branchSummary struct {
	Branch      string
	ReviewCount int
}

// openReviewsByBranch returns the open-review counts grouped by branch
// for rec. A missing or unreadable repo returns nil and logs the error, so
// the page still renders but a corrupt git state still shows in the logs.
func (s *Server) openReviewsByBranch(ctx context.Context, rec *registry.Repo) []branchSummary {
	recs, err := s.reviews().ListReviews(ctx, rec.RepoID(), store.Filter{Status: store.StatusOpen})
	if err != nil {
		log.ErrorContext(ctx, "ui openReviewsByBranch list reviews", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	byBranch := map[string]int{}
	for _, r := range recs {
		byBranch[r.Review.BranchName]++
	}
	out := make([]branchSummary, 0, len(byBranch))
	for branch, count := range byBranch {
		out = append(out, branchSummary{Branch: branch, ReviewCount: count})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Branch < out[j].Branch })
	return out
}

func readableNamespaceRepos(all []registry.Repo, ns string, viewer *users.User) []registry.Repo {
	repoRows := make([]registry.Repo, 0, len(all))
	for i := range all {
		rec := &all[i]
		if rec.Namespace != ns || !authz.CanRead(viewer, rec) {
			continue
		}
		repoRows = append(repoRows, *rec)
	}
	return repoRows
}

func namespaceRepoListCopy(canManage bool) (sectionTitle, emptyMessage string) {
	if canManage {
		return "Owned repositories", "No owned repos yet. Use gs repo create to make one."
	}
	return "Repositories", "No repositories visible."
}

func namespaceView(o namespace.Owner, repoCount int) views.ReposPageNamespace {
	tagline := "Repositories owned by @" + o.Handle + "."
	if o.Kind == namespace.KindOrg {
		tagline = "Repositories in the @" + o.Handle + " organization."
	}
	return views.ReposPageNamespace{
		Handle:      o.Handle,
		DisplayName: o.DisplayName,
		Kind:        o.Kind,
		Tagline:     tagline,
		RepoCount:   repoCount,
		AvatarURL:   o.AvatarURL,
	}
}
