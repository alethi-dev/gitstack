package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/prefetch"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleRepoStacks serves GET /{ns}/{name}/stacks, the repo's stacks page,
// in three shapes from one URL: the full page; the table region with its
// tabs and chips out of band, for an htmx navigation that targets
// views.StacksListTarget (a tab, chip, search, sort, page, or live
// refresh); and, with ?fragment=cards, the visible open rows' stack cards
// as out-of-band swaps into their slots (loaded on the table's first hover,
// like the repo home's).
func (s *Server) handleRepoStacks(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.renderNotFound(w, r)
		return
	}
	ctx := r.Context()
	signedIn := user != nil && user.ULID != ""
	q := parseStacksQuery(r.URL.Query(), signedIn)

	st, ok := s.loadDashboardStates(ctx, user, []registry.Repo{*rec})[rec.QualifiedName()]
	if !ok {
		s.serverError(w, r, "load stacks failed", nil, "repo", rec.QualifiedName())
		return
	}
	now := time.Now()
	_, evaluated := evaluateDashboardRepo(user, st, s.stateHandles(r.Context(), st), now)
	open := openStackEntries(evaluated, st.Facts)
	openBranches := map[string]bool{}
	for _, e := range open {
		openBranches[e.Branch] = true
	}
	closed, err := loadClosedStacks(ctx, s.reviews(), rec, openBranches)
	if err != nil {
		s.serverError(w, r, "load stacks failed", err)
		return
	}
	for _, es := range [][]stackEntry{open, closed} {
		for i := range es {
			es[i].Label = views.StackLabel(ctx, es[i].Branch)
		}
	}
	list, visible := buildStacksList(ns, name, q, open, closed, signedIn, now)

	w.Header().Add("Vary", "HX-Request, HX-Target")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Live state, like the repo home's Open stacks: Back must refetch. A
	// prefetch is reused only by the click's htmx request (ui/prefetch).
	if !prefetch.Requested(r) {
		w.Header().Set("Cache-Control", "no-store")
	}
	if r.URL.Query().Get("fragment") == "cards" {
		groups := stacksCardGroups(list)
		s.addClosedStackSummaries(ctx, rec, groups)
		for i := range groups {
			groups[i] = s.withStackPRURL(ctx, ns, name, groups[i])
		}
		_ = views.RepoStackCards(ns, name, groups).Render(ctx, w)
		return
	}
	decorateStacksRows(ctx, s.reviews(), s.repoID(ctx, ns, name), list.Rows, visible, s.historyPeople(ctx))
	if stacksCardGroups(list) != nil {
		list.CardsURL = stacksCardsURL(list.URL)
	}
	list.EventsURL = "/api/v1/repos/" + ns + "/" + name + "/events?repo=1"
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == views.StacksListTarget {
		// The toolbar form submits every field, defaults and empties
		// included; the address bar shows the view's short URL instead.
		// Chip and pager links are already short and push a history
		// entry, which this header would override, so they don't get it.
		if r.URL.RequestURI() != list.URL {
			w.Header().Set("HX-Replace-Url", list.URL)
		}
		_ = views.StacksFragment(list).Render(ctx, w)
		return
	}
	_ = views.StacksPage(views.StacksPageData{Namespace: ns, Name: name, CSRF: csrf, List: list}).Render(ctx, w)
}

// stacksCardGroups are the visible rows that get a stack card: every row
// with a review, open or closed. nil when there are none.
func stacksCardGroups(list views.StacksList) []views.RepoHomeBranchGroup {
	var out []views.RepoHomeBranchGroup
	for _, row := range list.Rows {
		if len(row.Group.Reviews) > 0 {
			out = append(out, row.Group)
		}
	}
	return out
}

// addClosedStackSummaries gives each closed stack's card its description,
// which the closed stacks don't load: a stack's description outlives its
// landing until its branch is deleted, and the review index (cached on the
// review refs) carries each branch's opening paragraph. A failed read
// leaves the cards without one.
func (s *Server) addClosedStackSummaries(ctx context.Context, rec *registry.Repo, groups []views.RepoHomeBranchGroup) {
	closed := false
	for _, g := range groups {
		closed = closed || g.Closed != ""
	}
	if !closed {
		return
	}
	idx, err := s.loadNavReviewIndex(ctx, rec.RepoID(), "")
	if err != nil {
		log.WarnContext(ctx, "stacks closed descriptions", "repo", rec.QualifiedName(), "err", err)
		return
	}
	summary := map[string]string{}
	for _, e := range idx {
		if e.Summary != "" {
			summary[e.Branch] = e.Summary
		}
	}
	for i := range groups {
		if groups[i].Closed != "" && groups[i].Description == "" {
			groups[i].Description = summary[groups[i].BranchName]
		}
	}
}

// stacksCardsURL is the cards fragment for the view at listURL.
func stacksCardsURL(listURL string) string {
	sep := "?"
	if strings.Contains(listURL, "?") {
		sep = "&"
	}
	return listURL + sep + "fragment=cards"
}

// decorateStacksRows fills what only the visible page pays for: each row's
// author, and each open row's open threads (one batched read of the page's
// reviews' signals). A failed thread read leaves the counts unknown.
func decorateStacksRows(ctx context.Context, reviews reviewSignalReader, repo gitserver.RepoID, rows []views.StacksRow, visible []stackEntry, people *historyPeople) {
	var ids []string
	for i, e := range visible {
		rows[i].Author = people.Author(ctx, e.AuthorReview)
		if e.View == nil {
			continue
		}
		for _, r := range e.Reviews {
			ids = append(ids, r.ReviewID)
		}
	}
	if len(ids) == 0 {
		return
	}
	signals, err := reviews.Signals(ctx, repo, ids)
	if err != nil {
		log.WarnContext(ctx, "stacks open threads", "err", err)
		return
	}
	counts := make(map[string]int, len(signals))
	for id, sig := range signals {
		counts[id] = sig.OpenThreads
	}
	for i, e := range visible {
		if e.View == nil {
			continue
		}
		n := 0
		for _, r := range e.Reviews {
			n += counts[r.ReviewID]
		}
		rows[i].Threads = n
	}
}
