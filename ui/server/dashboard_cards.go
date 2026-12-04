package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Reviews view's stack cards: the repo page's card for each visible
// row, loaded on the table's first hover or focus in one request for the
// whole page, whichever repos its rows come from.

// dashboardCardsMax caps the stacks one request may name: a page shows
// at most views.DashboardMaxPageSize, so anything past this is not the page.
const dashboardCardsMax = 50

// handleDashboardStackCards serves GET /-/dashboard/stack-cards?s=<ns>/<name>:<branch>...:
// one out-of-band swap per named stack into its row's card slot
// (views.DashboardStackCards). Each repo is gated like its own page, and
// its stacks are evaluated as on the dashboard, from the same cached facts
// and signals; a named branch with no open stack gets its recently landed
// stack's card, as the Landed filter lists it. The card itself reads the
// same for every viewer.
func (s *Server) handleDashboardStackCards(w http.ResponseWriter, r *http.Request) {
	viewer, _, _ := s.currentUser(r)
	keys := r.URL.Query()["s"]
	if len(keys) > dashboardCardsMax {
		keys = keys[:dashboardCardsMax]
	}
	wanted := map[string]map[string]bool{}
	var recs []registry.Repo
	for _, k := range keys {
		repo, branch, ok := strings.Cut(k, ":")
		ns, name, ok2 := strings.Cut(repo, "/")
		if !ok || !ok2 || branch == "" {
			continue
		}
		if wanted[repo] == nil {
			rec, found := s.opts.Repos.Get(r.Context(), ns, name)
			if !found || !authz.CanRead(viewer, rec) {
				continue
			}
			wanted[repo] = map[string]bool{}
			recs = append(recs, *rec)
		}
		wanted[repo][branch] = true
	}
	states := s.loadDashboardStates(r.Context(), viewer, recs)
	now := time.Now()
	var cards []views.DashboardStackCard
	for _, rec := range recs {
		st, ok := states[rec.QualifiedName()]
		if !ok {
			continue
		}
		desc := map[string]string{}
		for _, l := range st.Facts.lines {
			desc[l.Branch] = l.Description
		}
		_, stacks := evaluateDashboardRepo(viewer, st, s.stateHandles(r.Context(), st), now)
		for _, v := range stacks {
			if !wanted[rec.QualifiedName()][v.Branch] {
				continue
			}
			delete(wanted[rec.QualifiedName()], v.Branch)
			g := s.withStackPRURL(r.Context(), rec.Namespace, rec.Name, dashboardStackGroup(v, now))
			g.Description = desc[v.Branch]
			cards = append(cards, views.DashboardStackCard{Namespace: rec.Namespace, Name: rec.Name, Group: g})
		}
	}
	// A named stack with no open review is a Landed row's.
	var landedRecs []registry.Repo
	for _, rec := range recs {
		if len(wanted[rec.QualifiedName()]) > 0 {
			landedRecs = append(landedRecs, rec)
		}
	}
	landed := s.loadDashboardLanded(r.Context(), landedRecs, now)
	for i := range landedRecs {
		rec := &landedRecs[i]
		for _, l := range landed[rec.QualifiedName()] {
			if !wanted[rec.QualifiedName()][l.Branch] {
				continue
			}
			g := s.withStackPRURL(r.Context(), rec.Namespace, rec.Name, landedStackGroup(rec, l, now))
			cards = append(cards, views.DashboardStackCard{Namespace: rec.Namespace, Name: rec.Name, Group: g})
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Live state, like the repo home's cards.
	w.Header().Set("Cache-Control", "no-store")
	_ = views.DashboardStackCards(cards).Render(r.Context(), w)
}

// dashboardStackGroup is an evaluated open stack as the repo home's stack
// chip and card read it: its reviews bottom-up and its last push.
func dashboardStackGroup(v stackView, now time.Time) views.RepoHomeBranchGroup {
	g := views.RepoHomeBranchGroup{
		BranchName: v.Branch, Active: true,
		Reviews: v.Entries, OpenReviewCount: len(v.Entries),
	}
	if !v.At.IsZero() {
		g.LastActivity = relativeTimeShortAt(v.At, now)
	}
	return g
}
