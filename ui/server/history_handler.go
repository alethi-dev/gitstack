package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// historyRequest is the resolved context every History handler starts from.
type historyRequest struct {
	ns, name, csrf string
	repo           gitserver.RepoID
	history        gitserver.History
	reviews        gitserver.ReviewReads
	branch         string
	defaultBranch  string
	clock          historyClock
}

// resolveHistory gates read access and resolves the branch (?branch=,
// default: the repo's default branch). ok=false means a response was
// already written.
func (s *Server) resolveHistory(w http.ResponseWriter, r *http.Request) (historyRequest, bool) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	csrf, ok := s.resolveReadableRepo(w, r, ns, name)
	if !ok {
		return historyRequest{}, false
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.renderNotFound(w, r)
		return historyRequest{}, false
	}
	repo := s.repoID(r.Context(), ns, name)
	def := headBranch(r.Context(), s.gitReads(), repo)
	branch := def
	if q := r.URL.Query().Get("branch"); q != "" {
		// A branch name, "HEAD" (headBranch's fallback), a tag, or a SHA;
		// anything else is a 404.
		if _, err := resolveCommitID(r.Context(), s.gitReads(), repo, q); err != nil {
			s.renderUnknownRev(w, r, repo, q)
			return historyRequest{}, false
		}
		branch = q
	}
	return historyRequest{
		ns: ns, name: name, csrf: csrf, repo: repo, history: s.history(), reviews: s.reviews(),
		branch: branch, defaultBranch: def,
		clock: newHistoryClock(s.opts.HistoryNow()),
	}, true
}

// historyHeader builds the shared header: branch picker and tab counts.
func (s *Server) historyHeader(r *http.Request, h historyRequest, tab string, landedCount int) (views.HistoryHeader, error) {
	onto, err := landedOntoBranches(r.Context(), h.reviews, h.repo)
	if err != nil {
		return views.HistoryHeader{}, err
	}
	bq := historyBranchQuery(h.branch, h.defaultBranch)
	// The tabs keep a path filter: both tabs understand it.
	if p, ok := cleanHistoryPath(r.URL.Query().Get("path")); ok {
		bq.Set("path", p)
	}
	return views.HistoryHeader{
		Namespace:    h.ns,
		Name:         h.name,
		CSRF:         h.csrf,
		Branch:       h.branch,
		Branches:     historyBranchOptions(h.ns, h.name, tab, h.branch, h.defaultBranch, onto),
		Tab:          tab,
		ReviewsURL:   historyURL(h.ns, h.name, views.HistoryTabReviews, bq),
		CommitsURL:   historyURL(h.ns, h.name, views.HistoryTabCommits, bq),
		ReviewsCount: landedCount,
		CommitsCount: countBranchCommits(r.Context(), h.history, h.repo, h.branch),
	}, nil
}

// parseOffset reads ?offset= (default 0). ok=false means a 400 was written.
func parseOffset(w http.ResponseWriter, r *http.Request) (int, bool) {
	q := r.URL.Query().Get("offset")
	if q == "" {
		return 0, true
	}
	n, err := strconv.Atoi(q)
	if err != nil || n < 0 {
		http.Error(w, "offset must be a non-negative integer", http.StatusBadRequest)
		return 0, false
	}
	return n, true
}

// historyLiveTarget is the htmx target a live filter change swaps.
const historyLiveTarget = "history-results"

// historyRender picks the response shape: the load-more page, the live
// filter swap, or the full page. The same URL serves all three, so caches
// are told the response varies on the htmx headers.
func historyRender(w http.ResponseWriter, r *http.Request) (more, live bool) {
	w.Header().Add("Vary", "HX-Request, HX-Target")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.URL.Query().Get("fragment") == "more" {
		w.Header().Set("Cache-Control", "no-store")
		return true, false
	}
	return false, isHistoryLive(r)
}

// isHistoryLive reports a live filter keystroke (the search box's htmx
// request), as opposed to a page load or a load-more.
func isHistoryLive(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == historyLiveTarget
}

// handleHistoryPaths serves GET /{ns}/{name}/history/paths: the Path chip's
// suggestions for ?pq=, files and directories on the branch, each linking
// the current view (?tab= plus its filters) with that path applied. The
// paths come from the navbar search's cached file index.
func (s *Server) handleHistoryPaths(w http.ResponseWriter, r *http.Request) {
	h, ok := s.resolveHistory(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tab := views.HistoryTabReviews
	if r.URL.Query().Get("tab") == views.HistoryTabCommits {
		tab = views.HistoryTabCommits
	}
	v := historyView{ns: h.ns, name: h.name, tab: tab,
		branchQ: historyBranchQuery(h.branch, h.defaultBranch),
		f:       parseHistoryFilter(r.URL.Query()).forTab(tab).settle(true)}
	out := views.HistoryPathOptions{Query: strings.TrimSpace(r.URL.Query().Get("pq"))}
	if sha, err := h.history.ResolveCommit(ctx, h.repo, h.branch); err == nil {
		entries, err := s.historyPathEntries(ctx, h.repo, sha)
		if err != nil {
			s.serverError(w, r, "load paths failed", err)
			return
		}
		for _, e := range suggestHistoryPaths(entries, out.Query, historyPathSuggestMax) {
			f := v.f
			f.Path = e.path
			out.Items = append(out.Items, views.HistoryPathOption{Path: e.path, Dir: e.dir, URL: v.url(f)})
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.HistoryPathMenu(out).Render(ctx, w)
}

// handleHistoryReviews serves GET /{ns}/{name}/history: the Reviews tab, the
// branch's landed reviews grouped by land action and day, newest first,
// narrowed by the URL's filters (history_filters.go).
func (s *Server) handleHistoryReviews(w http.ResponseWriter, r *http.Request) {
	h, ok := s.resolveHistory(w, r)
	if !ok {
		return
	}
	offset, ok := parseOffset(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	all, err := historyLanded(ctx, h.reviews, h.repo, h.branch)
	if err != nil {
		s.serverError(w, r, "load landed reviews failed", err)
		return
	}
	people := s.historyPeople(ctx)
	v := historyView{ns: h.ns, name: h.name, tab: views.HistoryTabReviews,
		branchQ: historyBranchQuery(h.branch, h.defaultBranch),
		f:       parseHistoryFilter(r.URL.Query()).forTab(views.HistoryTabReviews).settle(isHistoryLive(r))}
	if v.f, err = v.f.withPath(ctx, h.history, h.repo, h.branch); err != nil {
		s.serverError(w, r, "load path history failed", err)
		return
	}
	if historyJumpRedirect(w, r, h, v, all, people) {
		return
	}
	var approved map[string]bool
	if v.f.Approved != "" {
		approvals, err := approvalsBy(ctx, h.reviews, h.repo, all)
		if err != nil {
			s.serverError(w, r, "load approvals failed", err)
			return
		}
		approved = approvedSet(ctx, approvals, people, v.f.Approved)
	}
	days, total, moreURL, buckets := buildHistoryReviews(ctx, h.ns, h.name, all, historyReviewsQuery{
		Offset:    offset,
		Collapse:  v.f.Q == "",
		Filter:    v.f.reviewMatcher(ctx, people, approved, h.clock),
		PageQuery: v.f.query(v.branchQ),
	}, people, h.clock)
	data := views.HistoryReviewsData{Days: days, Total: total, MoreURL: moreURL, Buckets: buckets}

	more, live := historyRender(w, r)
	if more {
		_ = views.HistoryReviewsMore(data).Render(ctx, w)
		return
	}
	data.Side = historyReviewsSide(ctx, v, all, people, approved, h.clock)
	data.Filters = buildFilters(v, "Filter by title, R-id, SHA or stack")
	if live {
		data.Jump = liveHistoryJump(ctx, h, v, all, people)
		_ = views.HistoryReviewsLive(data).Render(ctx, w)
		return
	}
	data.Header, err = s.historyHeader(r, h, views.HistoryTabReviews, len(all))
	if err != nil {
		s.serverError(w, r, "load history failed", err)
		return
	}
	_ = views.HistoryReviewsPage(data).Render(ctx, w)
}

// historyReviewsSide is the Reviews tab's rail: landed per day, landed by,
// and author, counted over the whole branch.
// Standard faceting: each facet counts the reviews every other active filter
// keeps (its own selection aside), and the strip ignores only the date
// filter.
func historyReviewsSide(ctx context.Context, v historyView, all []landedEntry, people *historyPeople, approved map[string]bool, c historyClock) views.HistorySide {
	keep := func(clear func(*historyFilter)) func(landedEntry) bool {
		f := v.f
		clear(&f)
		return f.reviewMatcher(ctx, people, approved, c)
	}
	byKeep := keep(func(f *historyFilter) { f.By = "" })
	authorKeep := keep(func(f *historyFilter) { f.Author = "" })
	dateKeep := keep(func(f *historyFilter) { f.Day, f.Range = "", "" })
	var times []time.Time
	var by, authors []views.HistoryPerson
	for _, e := range all {
		if dateKeep(e) {
			times = append(times, e.At)
		}
		if byKeep(e) {
			by = append(by, people.Person(ctx, e.Rev.LandedByULID))
		}
		if authorKeep(e) {
			authors = append(authors, people.Author(ctx, e.Rev))
		}
	}
	side := buildStrip(v, times, "reviews landed", c)
	side.StripTitle = "Landed per day"
	side.Facets = []views.HistoryFacet{
		buildFacet(v, "Landed by", "by", v.f.By, countPeople(by)),
		buildFacet(v, "Author", "author", v.f.Author, countPeople(authors)),
	}
	return side
}

// handleHistoryApprovers serves GET /{ns}/{name}/history/approvers: the
// Approved-by chip's menu, loaded when the chip first opens (approvals cost
// a projection per review, so the page itself never computes them).
func (s *Server) handleHistoryApprovers(w http.ResponseWriter, r *http.Request) {
	h, ok := s.resolveHistory(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	all, err := historyLanded(ctx, h.reviews, h.repo, h.branch)
	if err != nil {
		s.serverError(w, r, "load landed reviews failed", err)
		return
	}
	approvals, err := approvalsBy(ctx, h.reviews, h.repo, all)
	if err != nil {
		s.serverError(w, r, "load approvals failed", err)
		return
	}
	people := s.historyPeople(ctx)
	v := historyView{ns: h.ns, name: h.name, tab: views.HistoryTabReviews,
		branchQ: historyBranchQuery(h.branch, h.defaultBranch),
		f:       parseHistoryFilter(r.URL.Query()).forTab(views.HistoryTabReviews).settle(isHistoryLive(r))}
	if v.f, err = v.f.withPath(ctx, h.history, h.repo, h.branch); err != nil {
		s.serverError(w, r, "load path history failed", err)
		return
	}
	// Count approvals over the reviews the other filters keep.
	others := v.f
	others.Approved = ""
	keep := others.reviewMatcher(ctx, people, nil, h.clock)
	var approvers []views.HistoryPerson
	for _, e := range all {
		if !keep(e) {
			continue
		}
		for _, u := range approvals[e.Rev.ReviewID] {
			approvers = append(approvers, people.Person(ctx, u))
		}
	}
	facet := buildFacet(v, "", "approved", v.f.Approved, countPeople(approvers))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.HistoryApproversMenu(views.HistoryApprovers{Items: facet.Items}).Render(ctx, w)
}

// handleHistoryCommits serves GET /{ns}/{name}/history/commits: the
// Commits tab, the branch's commits by day, each tied to the review that
// landed it, narrowed by the URL's filters.
func (s *Server) handleHistoryCommits(w http.ResponseWriter, r *http.Request) {
	h, ok := s.resolveHistory(w, r)
	if !ok {
		return
	}
	offset, ok := parseOffset(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	landed, err := historyLanded(ctx, h.reviews, h.repo, h.branch)
	if err != nil {
		s.serverError(w, r, "load landed reviews failed", err)
		return
	}
	commits, truncated, err := loadBranchLog(ctx, h.history, h.repo, h.branch, historyCommitsScanMax)
	if err != nil {
		s.serverError(w, r, "load commits failed", err)
		return
	}
	all := joinLanded(commits, landed)
	people := s.historyPeople(ctx)
	v := historyView{ns: h.ns, name: h.name, tab: views.HistoryTabCommits,
		branchQ: historyBranchQuery(h.branch, h.defaultBranch),
		f:       parseHistoryFilter(r.URL.Query()).forTab(views.HistoryTabCommits).settle(isHistoryLive(r))}
	if v.f, err = v.f.withPath(ctx, h.history, h.repo, h.branch); err != nil {
		s.serverError(w, r, "load path history failed", err)
		return
	}
	if historyJumpRedirect(w, r, h, v, landed, people) {
		return
	}
	days, total, moreURL, buckets := buildHistoryCommits(ctx, h.history, h.repo, all, historyCommitsQuery{
		Offset:    offset,
		Filter:    v.f.commitMatcher(ctx, people, h.clock),
		PageQuery: v.f.query(v.branchQ),
	}, people, h.clock)
	data := views.HistoryCommitsData{
		Days: days, Total: total, MoreURL: moreURL, Buckets: buckets,
		Truncated: truncated, ScanMax: historyCommitsScanMax,
	}

	more, live := historyRender(w, r)
	if more {
		_ = views.HistoryCommitsMore(data).Render(ctx, w)
		return
	}
	data.Side = historyCommitsSide(ctx, v, all, people, h.clock)
	data.Filters = buildFilters(v, "Filter by message, SHA, R-id or stack")
	if live {
		data.Jump = liveHistoryJump(ctx, h, v, landed, people)
		_ = views.HistoryCommitsLive(data).Render(ctx, w)
		return
	}
	data.Header, err = s.historyHeader(r, h, views.HistoryTabCommits, len(landed))
	if err != nil {
		s.serverError(w, r, "load history failed", err)
		return
	}
	_ = views.HistoryCommitsPage(data).Render(ctx, w)
}

// historyCommitsSide is the Commits tab's rail: commits per day, author,
// and whether a commit came from a review.
// Standard faceting, as on the Reviews tab: each facet counts what every
// other active filter keeps, and the strip ignores only the date filter.
func historyCommitsSide(ctx context.Context, v historyView, all []historyCommit, people *historyPeople, c historyClock) views.HistorySide {
	keep := func(clear func(*historyFilter)) func(historyCommit) bool {
		f := v.f
		clear(&f)
		return f.commitMatcher(ctx, people, c)
	}
	authorKeep := keep(func(f *historyFilter) { f.Author = "" })
	showKeep := keep(func(f *historyFilter) { f.Show = "" })
	dateKeep := keep(func(f *historyFilter) { f.Day, f.Range = "", "" })
	var times []time.Time
	var authors []views.HistoryPerson
	shown, unreviewed := 0, 0
	for _, hc := range all {
		if dateKeep(hc) {
			times = append(times, hc.At)
		}
		if authorKeep(hc) {
			authors = append(authors, commitAuthor(ctx, hc, people))
		}
		if showKeep(hc) {
			shown++
			if hc.Landed == nil {
				unreviewed++
			}
		}
	}
	side := buildStrip(v, times, "commits", c)
	show := v.f
	show.Show = ""
	notReviewed := v.f
	notReviewed.Show = "unreviewed"
	side.StripTitle = "Commits per day"
	side.Facets = []views.HistoryFacet{
		buildFacet(v, "Author", "author", v.f.Author, countPeople(authors)),
		{Title: "Show", Items: []views.HistoryFacetItem{
			{Label: "All commits", Count: shown, URL: v.url(show), On: v.f.Show == ""},
			{Label: "Not from a review", Count: unreviewed, URL: v.url(toggled(v.f, "show", "unreviewed")), On: v.f.Show == "unreviewed"},
		}},
	}
	return side
}

// liveHistoryJump is the jump dropdown for a live filter change: filled
// when the search text is a SHA prefix or an R-id, empty (closed) otherwise.
func liveHistoryJump(ctx context.Context, h historyRequest, v historyView, landed []landedEntry, people *historyPeople) views.HistoryJump {
	if !historyJumpable(v.f.Q) {
		return views.HistoryJump{}
	}
	return historyJump(ctx, h.reviews, h.history, h.repo, v.f.Q, landed, people, h.clock)
}

// historyJumpRedirect handles a plain form submit (?jump=1, sent only when
// htmx is not driving the form): a search that names exactly one commit or
// review goes straight there. It reports whether it redirected.
func historyJumpRedirect(w http.ResponseWriter, r *http.Request, h historyRequest, v historyView, landed []landedEntry, people *historyPeople) bool {
	if r.URL.Query().Get("jump") != "1" || !historyJumpable(v.f.Q) {
		return false
	}
	target, err := historyJumpTarget(historyJump(r.Context(), h.reviews, h.history, h.repo, v.f.Q, landed, people, h.clock))
	if err != nil {
		return false
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
	return true
}

// redirectToHistory answers an old History URL with a permanent redirect to
// its replacement, keeping the query (branch and any filters). A target a
// browser would read as another host (an empty namespace starts it "//")
// is a 404 instead.
func redirectToHistory(tab string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ns := chi.URLParam(r, "ns")
		name := chi.URLParam(r, "name")
		q := r.URL.Query()
		q.Del("offset")
		q.Del("fragment")
		target := historyURL(url.PathEscape(ns), url.PathEscape(name), tab, q)
		if nextpath.OffHost(target) {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	}
}
