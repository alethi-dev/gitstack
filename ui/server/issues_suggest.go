package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/searchmatch"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// suggestMax caps each group of a composer's suggestions.
const suggestMax = 6

// handleIssuesSuggest serves GET /{ns}/{name}/issues/suggest?p=&q=, the
// rows a composer offers as someone types a reference: p is what they
// typed before the rest ("#", "@", "R", or an issue prefix such as "I" or
// "ENG-") and q the rest so far (digits, or words of a title after "#").
//
//   - "@" suggests the people with write on the repo whose handle starts
//     with q;
//   - "R" suggests reviews whose number starts with q;
//   - an issue prefix suggests that tracker's issues whose number starts
//     with q;
//   - "#" suggests the issues of the tracker answering to "#" (every
//     tracker the viewer sees when none does), matched on number or
//     title, and reviews.
//
// Each row inserts the reference as people type it now. It is gated by
// read access and shows only the sources the viewer sees; a p it does not
// know answers no rows.
func (s *Server) handleIssuesSuggest(w http.ResponseWriter, r *http.Request) {
	rec, _ := s.opts.Repos.Get(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	user, _, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	viewer := issueViewerOf(user, rec)
	p, q := r.URL.Query().Get("p"), strings.TrimSpace(r.URL.Query().Get("q"))
	var groups []views.IssueSuggestGroup
	switch p {
	case "@":
		groups = s.suggestPeople(r.Context(), *rec, q)
	case "R":
		groups = s.suggestReviews(r.Context(), *rec, q)
	default:
		groups = s.suggestIssues(r.Context(), *rec, viewer, p, q)
		if p == "#" {
			groups = append(groups, s.suggestReviews(r.Context(), *rec, q)...)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.IssueSuggest(groups).Render(r.Context(), w)
}

// suggestIssues is the Issues group for prefix p and q.
func (s *Server) suggestIssues(ctx context.Context, rec registry.Repo, viewer issueViewer, p, q string) []views.IssueSuggestGroup {
	if s.opts.IssueTrackers == nil {
		return nil
	}
	visible, err := visibleIssueSources(ctx, s.issuePageDeps(), rec, viewer)
	if err != nil {
		return nil
	}
	var srcs []issues.Source
	for _, src := range visible {
		if slices.Contains(issues.Prefixes(src.In), p) {
			srcs = append(srcs, src)
		}
	}
	if len(srcs) == 0 && p == "#" {
		srcs = visible
	}
	if len(srcs) == 0 {
		return nil
	}
	lq := issues.ListQuery{CanWrite: viewer.CanWrite}
	digits := q != "" && strings.Trim(q, "0123456789") == ""
	switch {
	case digits:
		// A number typed so far names that issue and the ones whose
		// numbers it starts, up to two digits more.
		lq.OnlyRefs = true
		keys := []string{q}
		for i := range 110 {
			keys = append(keys, q+strconv.Itoa(i))
		}
		for _, src := range srcs {
			for _, k := range keys {
				if src.Tracker.ValidKey(src.In, k) {
					lq.Refs = append(lq.Refs, issues.Ref{IntegrationID: src.In.ID, Key: k})
				}
			}
		}
	case q != "":
		lq.Title = q
	default:
		lq.State = connect.StateOpen
	}
	page, err := issues.ListSources(ctx, srcs, lq)
	if err != nil {
		return nil
	}
	items := page.Items
	if digits {
		slices.SortStableFunc(items, func(a, b issues.Item) int {
			return len(a.Issue.Key) - len(b.Issue.Key)
		})
	}
	g := views.IssueSuggestGroup{Label: "Issues"}
	for _, it := range items[:min(len(items), suggestMax)] {
		ref := it.Source.Ref(it.Issue.Key)
		g.Rows = append(g.Rows, views.IssueSuggestRow{
			Insert: ref, ID: ref, Title: it.Issue.Title,
			State: string(it.Issue.State), StateReason: it.Issue.Reason, Status: issueSuggestState(it.Issue),
		})
	}
	if len(g.Rows) == 0 {
		return nil
	}
	return []views.IssueSuggestGroup{g}
}

// issueSuggestState is an issue row's state word.
func issueSuggestState(iss connect.Issue) string {
	if iss.State == connect.StateOpen {
		return "Open"
	}
	switch iss.Reason {
	case connect.ReasonNotPlanned:
		return "Not planned"
	case connect.ReasonDuplicate:
		return "Duplicate"
	}
	return "Closed"
}

// suggestReviews is the Reviews group: reviews whose number starts with q
// (digits), or whose title holds q's words, else the newest open ones.
func (s *Server) suggestReviews(ctx context.Context, rec registry.Repo, q string) []views.IssueSuggestGroup {
	idx, err := s.loadNavReviewIndex(ctx, rec.RepoID(), versionAt(s.navReviewIndexVersions(ctx, []registry.Repo{rec}), 0))
	if err != nil {
		return nil
	}
	digits := q != "" && strings.Trim(q, "0123456789") == ""
	mq := searchmatch.New(q)
	var hits []navReviewEntry
	for _, e := range idx {
		switch {
		case digits:
			if !strings.HasPrefix(e.ReviewID, "R"+q) {
				continue
			}
		case q != "":
			if mq.Match(e.titleFold, false) == searchmatch.None {
				continue
			}
		default:
			if e.Status != store.StatusOpen {
				continue
			}
		}
		hits = append(hits, e)
	}
	slices.SortStableFunc(hits, func(a, b navReviewEntry) int {
		if ao, bo := a.Status == store.StatusOpen, b.Status == store.StatusOpen; ao != bo {
			if ao {
				return -1
			}
			return 1
		}
		return b.num - a.num
	})
	g := views.IssueSuggestGroup{Label: "Reviews"}
	for _, e := range hits[:min(len(hits), suggestMax)] {
		g.Rows = append(g.Rows, views.IssueSuggestRow{Insert: e.ReviewID, ID: e.ReviewID, Title: e.Title,
			Review: true, Status: navSearchStatusLabel[e.Status]})
	}
	if len(g.Rows) == 0 {
		return nil
	}
	return []views.IssueSuggestGroup{g}
}

// suggestPeople is the People group: everyone with write on rec whose
// handle starts with q.
func (s *Server) suggestPeople(ctx context.Context, rec registry.Repo, q string) []views.IssueSuggestGroup {
	g := views.IssueSuggestGroup{Label: "People"}
	for _, p := range s.issueAssignable(ctx, rec) {
		if !strings.HasPrefix(strings.ToLower(p.Handle), strings.ToLower(q)) {
			continue
		}
		g.Rows = append(g.Rows, views.IssueSuggestRow{Insert: "@" + p.Handle, Title: p.Handle, Person: &p})
		if len(g.Rows) == suggestMax {
			break
		}
	}
	if len(g.Rows) == 0 {
		return nil
	}
	return []views.IssueSuggestGroup{g}
}
