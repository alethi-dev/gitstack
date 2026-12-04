package server

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/a-h/templ"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The top bar's lazily loaded menu bodies. Each is a small htmx fragment the
// bar fetches the first time its menu opens, so a page render never pays for
// listing namespaces or repos.

// navRepoMenuMax caps how many repos the repo menu lists. The footer links
// to the namespace page, which lists every one.
const navRepoMenuMax = 50

// writeNavFragment renders a menu body. Menu contents depend on the viewer
// and change as repos are pushed, so they are never cached.
func writeNavFragment(w http.ResponseWriter, r *http.Request, c templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = c.Render(r.Context(), w)
}

// navViewer resolves the signed-in viewer for a menu fragment, answering 401
// when there is none. The bar only renders these menus for a signed-in
// viewer, so a signed-out request is a stale page or a direct fetch.
func (s *Server) navViewer(w http.ResponseWriter, r *http.Request) (*users.User, bool) {
	viewer, _, ok := s.currentUser(r)
	if !ok {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return nil, false
	}
	return viewer, true
}

// reposIn returns the registry rows in the given namespaces, name-sorted.
func (s *Server) reposIn(ctx context.Context, namespaces map[string]bool) []registry.Repo {
	var out []registry.Repo
	for _, rec := range s.opts.Repos.List(ctx) {
		if namespaces[rec.Namespace] {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].QualifiedName() < out[j].QualifiedName() })
	return out
}

// handleNavNamespaces renders the namespace menu: the viewer's personal
// namespace and every org they belong to, each with its repo count (the
// repos the dashboard would list there) and, for an org, its plan.
func (s *Server) handleNavNamespaces(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navViewer(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	namespaces := s.dashboardNamespaces(ctx, viewer)
	set := map[string]bool{}
	for _, ns := range namespaces {
		set[ns.Handle] = true
	}
	counts := map[string]int{}
	for _, rec := range dashboardHomeRepos(s.reposIn(ctx, set), viewer, namespaces) {
		counts[rec.Namespace]++
	}
	menu := views.NavNamespaceMenu{Current: r.URL.Query().Get("current")}
	if s.githubAppOn() {
		// Org creation lives in the dashboard's Organizations card, which
		// lists the GitHub orgs the viewer can turn into one.
		menu.NewOrgURL = "/" + url.PathEscape(viewer.Handle) + "#organizations-card"
	}
	for _, ns := range namespaces {
		item := views.NavNamespaceItem{
			Handle:    ns.Handle,
			URL:       "/" + url.PathEscape(ns.Handle),
			IsOrg:     ns.Handle != viewer.Handle,
			RepoCount: counts[ns.Handle],
			Current:   ns.Handle == menu.Current,
		}
		if item.IsOrg {
			item.Plan = s.navPlanLabel(ctx, ns.Handle)
			if s.opts.OrgNamespaces != nil {
				if org, found := s.opts.OrgNamespaces.ByHandle(ctx, ns.Handle); found {
					item.AvatarURL = org.AvatarURL
				}
			}
		} else {
			item.AvatarURL = viewer.GitHubAvatarURL
		}
		menu.Items = append(menu.Items, item)
	}
	writeNavFragment(w, r, views.NavNamespaceMenuBody(menu))
}

// handleNavRepos renders the repo menu for ?ns=: the repos there the viewer
// can read, most recently pushed first, each with its open review count.
// Recency is the newest branch tip (the same cached repo facts the dashboard
// reads), not a per-viewer history.
func (s *Server) handleNavRepos(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navViewer(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ns := r.URL.Query().Get("ns")
	if registry.ValidateNamespace(ns) != nil {
		http.Error(w, "invalid namespace", http.StatusBadRequest)
		return
	}
	var recs []registry.Repo
	for _, rec := range s.reposIn(ctx, map[string]bool{ns: true}) {
		if authz.CanRead(viewer, &rec) {
			recs = append(recs, rec)
		}
	}
	facts := s.loadRepoFactsAll(ctx, recs)
	lastPush := func(rec registry.Repo) time.Time {
		if f := facts[rec.QualifiedName()]; f != nil {
			return f.LastPush
		}
		return time.Time{}
	}
	sort.SliceStable(recs, func(i, j int) bool {
		return lastPush(recs[i]).After(lastPush(recs[j]))
	})
	menu := views.NavRepoMenu{
		Namespace:    ns,
		Current:      r.URL.Query().Get("current"),
		Total:        len(recs),
		NamespaceURL: "/" + url.PathEscape(ns),
	}
	for _, rec := range recs[:min(len(recs), navRepoMenuMax)] {
		open := 0
		if f := facts[rec.QualifiedName()]; f != nil {
			for _, stack := range f.Stacks {
				open += len(stack.Reviews)
			}
		}
		menu.Items = append(menu.Items, views.NavRepoItem{
			Name:        rec.Name,
			URL:         "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name),
			IconURL:     views.RepoIconURL(rec.Namespace, rec.Name, rec.IconVersion),
			OpenReviews: open,
			Private:     rec.Visibility == registry.VisibilityPrivate,
			Current:     rec.Name == menu.Current,
		})
	}
	writeNavFragment(w, r, views.NavRepoMenuBody(menu))
}
