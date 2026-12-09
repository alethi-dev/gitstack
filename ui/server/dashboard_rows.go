package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The dashboard's live rows: when the viewer's event stream reports a
// change to a visible row's checks or reviews, dashboard-live.js asks for
// just those rows and swaps each in by id, leaving the page and the other
// rows alone. The Reviews view's rows are stacks, the Repositories view's
// repos.

// handleDashboardReviewRows serves
// GET /-/dashboard/review-rows?s=<ns>/<name>:<branch>...&filter=<f>&lead=<key>:
// one out-of-band swap per named stack, each the whole Reviews row
// (views.DashboardReviewRows) as the page would render it now, under the
// page's filter, with its stack card filled in. lead names the row that
// may carry the page's one primary action (DashboardReviewList.Lead).
//
// Each repo is gated like its own page, and only the named stacks' repos
// are evaluated, from the same batched reads, cached facts and signals as
// the page (loadDashboardStates), so a request costs the same few queries
// however many rows it names. A named stack with no open review gets its
// recently landed row, read only then. One that is neither, or whose repo
// the viewer cannot read, gets nothing, and its row stays as it is.
func (s *Server) handleDashboardReviewRows(w http.ResponseWriter, r *http.Request) {
	viewer, _, ok := s.currentUser(r)
	if !ok || viewer == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	keys := r.URL.Query()["s"]
	if len(keys) > dashboardCardsMax {
		keys = keys[:dashboardCardsMax]
	}
	named := map[string]bool{}
	for _, k := range keys {
		repo, branch, ok := strings.Cut(k, ":")
		if _, _, ok2 := strings.Cut(repo, "/"); ok && ok2 && branch != "" {
			named[repo] = true
		}
	}
	// The repos in one read, as the page reads them, however many rows.
	var recs []registry.Repo
	if len(named) > 0 {
		for _, rec := range s.sortedHydratedRepos(ctx) {
			if named[rec.QualifiedName()] && authz.CanRead(viewer, &rec) {
				recs = append(recs, rec)
			}
		}
	}
	readable := map[string]bool{}
	for _, rec := range recs {
		readable[rec.QualifiedName()] = true
	}
	wanted := map[string]bool{}
	for _, k := range keys {
		if repo, _, _ := strings.Cut(k, ":"); readable[repo] {
			wanted[k] = true
		}
	}
	q := parseDashboardReviewQuery(r.URL.Query())
	lead := r.URL.Query().Get("lead")
	now := time.Now()

	states := s.loadDashboardStates(ctx, viewer, recs)
	ev := s.evaluateDashboardStates(ctx, viewer, recs, states)
	entries := dashboardReviewEntries(viewer.ULID, ev.Queue, ev.Stacks, nil, recs)
	found := map[string]bool{}
	for _, e := range entries {
		found[views.DashboardReviewKey(e.Repo.Namespace, e.Repo.Name, e.Branch)] = true
	}
	// A stack that landed since the page drew it.
	var landedRecs []registry.Repo
	for _, rec := range recs {
		for k := range wanted {
			if !found[k] && strings.HasPrefix(k, rec.QualifiedName()+":") {
				landedRecs = append(landedRecs, rec)
				break
			}
		}
	}
	if len(landedRecs) > 0 {
		landed := s.loadDashboardLanded(ctx, landedRecs, now)
		entries = dashboardReviewEntries(viewer.ULID, ev.Queue, ev.Stacks, landed, recs)
	}

	marks := map[string]dashboardNamespace{}
	for _, ns := range s.dashboardNamespaces(ctx, viewer) {
		marks[ns.Handle] = ns
	}
	handleOf := s.evalHandles(ctx, ev)
	var rows []views.DashboardReviewRow
	for _, e := range entries {
		key := views.DashboardReviewKey(e.Repo.Namespace, e.Repo.Name, e.Branch)
		if !wanted[key] {
			continue
		}
		delete(wanted, key)
		row := dashboardReviewRow(e, q.Filter, marks, handleOf, now)
		if key == lead && e.needsViewer() {
			row.ActionTone = views.DashboardActionPrimary
		}
		if row.Card {
			g := s.withStackPRURL(ctx, e.Repo.Namespace, e.Repo.Name, row.Group)
			if st, ok := states[e.Repo.QualifiedName()]; ok && e.View != nil {
				for _, l := range st.Facts.lines {
					if l.Branch == e.Branch {
						g.Description = l.Description
					}
				}
			}
			row.CardGroup = &g
		}
		rows = append(rows, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Live state, like the stack cards.
	w.Header().Set("Cache-Control", "no-store")
	_ = views.DashboardReviewRows(rows).Render(ctx, w)
}

// handleDashboardRepoRows serves GET /-/dashboard/repo-rows?r=<ns>/<name>...:
// one out-of-band swap per named repo, each the whole Repositories row
// (views.DashboardRepoRows) as the viewer's repo table would render it now:
// its base branch's checks (or those a land carried), policy state, stack
// chips and last push.
//
// A named repo gets a row only when the viewer's repo table lists it: in
// one of their namespaces or contributed to through a lane, and readable
// (authz.CanRead) by them. Any other gets nothing, and its row stays as it
// is. The rows come from the same batched reads as the table's
// (dashboardRepoEntries, dashboardTableStacks), scoped to the named repos,
// so a request costs the same queries however many rows it names.
func (s *Server) handleDashboardRepoRows(w http.ResponseWriter, r *http.Request) {
	viewer, _, ok := s.currentUser(r)
	if !ok || viewer == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	names := r.URL.Query()["r"]
	if len(names) > dashboardCardsMax {
		names = names[:dashboardCardsMax]
	}
	named := map[string]bool{}
	for _, n := range names {
		if ns, name, ok := strings.Cut(n, "/"); ok && ns != "" && name != "" && !strings.Contains(name, "/") {
			named[n] = true
		}
	}
	var namespaces []dashboardNamespace
	var recs []registry.Repo
	if len(named) > 0 {
		all := s.sortedHydratedRepos(ctx)
		namespaces = s.dashboardNamespaces(ctx, viewer)
		home := dashboardHomeRepos(all, viewer, namespaces)
		found := 0
		for _, rec := range home {
			if named[rec.QualifiedName()] {
				found++
			}
		}
		// A repo of no namespace of theirs may be one they contribute to;
		// that read only when the request names one.
		if found < len(named) {
			home = withContributed(all, home, s.contributedRepos(ctx, all, viewer))
		}
		for _, rec := range home {
			if named[rec.QualifiedName()] && authz.CanRead(viewer, &rec) {
				recs = append(recs, rec)
			}
		}
	}
	now := time.Now()
	list := views.DashboardRepoList{}
	for _, e := range s.dashboardRepoEntries(ctx, viewer, recs, namespaces) {
		list.Rows = append(list.Rows, dashboardRepoRow(e, now))
	}
	if len(list.Rows) > 0 {
		s.dashboardTableStacks(ctx, viewer, &list, recs)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Live state, like the Reviews rows.
	w.Header().Set("Cache-Control", "no-store")
	_ = views.DashboardRepoRows(list.Rows).Render(ctx, w)
}
