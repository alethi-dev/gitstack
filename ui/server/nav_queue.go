package server

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"slices"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The top bar's queue: a badge counting what waits on the viewer and a
// popover listing it, both from the same evaluation as the dashboard's "Your
// queue" (evaluateDashboard). That evaluation walks every repo the viewer
// works in, so the bar never runs it during a page render:
//
//   - the badge renders from navQueueCache when a fresh evaluation is there
//     (the page wrapper checks), and otherwise loads after the page from
//     GET /-/nav/queue/count, which evaluates and fills the cache;
//   - the popover loads from GET /-/nav/queue each time it opens, always
//     evaluating fresh, and refreshes the badge out of band;
//   - the dashboard evaluates the queue for its own card anyway, so it
//     fills the cache and renders its badge directly.

// navQueueTTL is how long an evaluated queue answers the badge. A stale
// badge is harmless: opening the popover always re-evaluates.
const navQueueTTL = 30 * time.Second

// navQueueCacheMax bounds the cache (one entry per recently active viewer).
const navQueueCacheMax = 1024

// navQueueMax caps the popover's rows; the rest are a link away, in the
// dashboard's Reviews view.
const navQueueMax = 8

type navQueueEntry struct {
	at    time.Time
	items []queueItem
	// issues are the open issues assigned to the viewer, which the badge
	// counts with the reviews.
	issues []issues.AssignedIssue
}

// count is what the badge shows: the stacks waiting on the viewer and the
// issues assigned to them.
func (e navQueueEntry) count() int { return len(e.items) + len(e.issues) }

// navQueueCache holds each viewer's last evaluated queue, keyed by user
// ULID. The zero value is ready to use.
type navQueueCache struct {
	mu      sync.Mutex
	entries map[string]navQueueEntry
}

// get returns ulid's queue if it was evaluated within navQueueTTL.
func (c *navQueueCache) get(ulid string, now time.Time) (navQueueEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[ulid]
	if !ok || now.Sub(e.at) >= navQueueTTL {
		return navQueueEntry{}, false
	}
	return e, true
}

// put records ulid's freshly evaluated queue, first dropping expired
// entries (and, if still full, an arbitrary one) to stay bounded.
func (c *navQueueCache) put(ulid string, items []queueItem, assigned []issues.AssignedIssue, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]navQueueEntry{}
	}
	if _, ok := c.entries[ulid]; !ok && len(c.entries) >= navQueueCacheMax {
		for k, e := range c.entries {
			if now.Sub(e.at) >= navQueueTTL {
				delete(c.entries, k)
			}
		}
		for k := range c.entries {
			if len(c.entries) < navQueueCacheMax {
				break
			}
			delete(c.entries, k)
		}
	}
	c.entries[ulid] = navQueueEntry{at: now, items: items, issues: assigned}
}

// drop forgets ulid's queue, so the next badge evaluates afresh (after a
// change that moves what waits on them, such as their PR queue setting).
func (c *navQueueCache) drop(ulid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, ulid)
}

// cachedQueueCount is the viewer's queue size when a fresh evaluation is
// cached, for rendering the badge without a fetch.
func (s *Server) cachedQueueCount(viewer *users.User) (int, bool) {
	e, ok := s.navQueue.get(viewer.ULID, time.Now())
	return e.count(), ok
}

// rememberQueue caches an evaluated queue for the badge, one item per
// stack (queuePerStack) so the badge counts what the dashboard's Needs you
// rows count, with the open issues assigned to the viewer, and returns
// what it cached.
func (s *Server) rememberQueue(ctx context.Context, viewer *users.User, items []queueItem) navQueueEntry {
	e := navQueueEntry{at: time.Now(), items: queuePerStack(items), issues: s.assignedIssues(ctx, viewer)}
	s.navQueue.put(viewer.ULID, e.items, e.issues, e.at)
	return e
}

// assignedIssues is the open issues assigned to viewer on repos they read
// and whose GitStack issues they see, for the queue. A repo they muted
// (queueMutedRepos) adds none.
func (s *Server) assignedIssues(ctx context.Context, viewer *users.User) []issues.AssignedIssue {
	src, ok := s.opts.IssueTrackers.(interface {
		Assigned(ctx context.Context, userULID string) ([]issues.AssignedIssue, error)
	})
	if !ok || viewer == nil {
		return nil
	}
	all, err := src.Assigned(ctx, viewer.ULID)
	if err != nil || len(all) == 0 {
		return nil
	}
	recs := map[string]registry.Repo{}
	for _, rec := range s.sortedHydratedRepos(ctx) {
		recs[rec.ID] = rec
	}
	muted := s.queueMutedRepos(ctx, viewer)
	deps := s.issuePageDeps()
	sees := map[string]bool{}
	var out []issues.AssignedIssue
	for _, a := range all {
		rec, ok := recs[a.RepoID]
		if !ok || muted[a.RepoID] {
			continue
		}
		k := a.RepoID + "/" + a.IntegrationID
		seen, asked := sees[k]
		if !asked {
			visible, err := visibleIssueSources(ctx, deps, rec, issueViewerOf(viewer, &rec))
			seen = err == nil && slices.ContainsFunc(visible, func(src issues.Source) bool { return src.In.ID == a.IntegrationID })
			sees[k] = seen
		}
		if seen {
			out = append(out, a)
		}
	}
	return out
}

// queuePerStack keeps the first item for each stack (repo and branch) of a
// queue in priority order, the item the dashboard's Reviews row leads with,
// so the top bar's badge and popover agree with the dashboard's Reviews count.
func queuePerStack(items []queueItem) []queueItem {
	seen := map[string]bool{}
	out := make([]queueItem, 0, len(items))
	for _, it := range items {
		k := it.Repo.QualifiedName() + "\x00" + it.Branch
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, it)
	}
	return out
}

// evaluateViewerQueue evaluates the viewer's queue exactly as the dashboard
// does (same repos, same reasons, same order), one item per stack, and
// caches it for the badge (rememberQueue).
func (s *Server) evaluateViewerQueue(ctx context.Context, viewer *users.User) navQueueEntry {
	namespaces := s.dashboardNamespaces(ctx, viewer)
	all := s.sortedHydratedRepos(ctx)
	recs := dashboardWorkRepos(all, viewer, namespaces, s.contributedRepos(ctx, all, viewer))
	return s.rememberQueue(ctx, viewer, s.evaluateDashboard(ctx, viewer, recs).Queue)
}

// navQueueReasonLabel names a queue group in the popover.
var navQueueReasonLabel = map[queueReason]string{
	reasonLand:         "Ready to land",
	reasonFail:         "Checks failing",
	reasonUncovered:    "Not in review",
	reasonRequested:    "Needs your review",
	reasonUpdated:      "Re-review",
	reasonContribution: "Contribution",
	reasonUnreviewed:   "Unreviewed",
}

// buildNavQueue groups the first navQueueMax items (already in queue order,
// so grouped by reason) into the popover's sections.
func buildNavQueue(viewer *users.User, items []queueItem, assigned []issues.AssignedIssue, recs map[string]registry.Repo) views.NavQueue {
	q := views.NavQueue{
		Total:        len(items) + len(assigned),
		DashboardURL: dashboardReviewsURL("/"+url.PathEscape(viewer.Handle), dashboardReviewQuery{}),
	}
	shown := items[:min(len(items), navQueueMax)]
	q.More = len(items) - len(shown)
	for _, it := range shown {
		reason := dashboardQueueReasonName[it.Reason]
		if n := len(q.Groups); n == 0 || q.Groups[n-1].Reason != reason {
			q.Groups = append(q.Groups, views.NavQueueGroup{Reason: reason, Label: navQueueReasonLabel[it.Reason]})
		}
		label := it.ReviewID
		if label == "" {
			label = it.Branch
		}
		meta := it.Repo.QualifiedName()
		if it.Detail != "" {
			meta += " · " + it.Detail
		}
		g := &q.Groups[len(q.Groups)-1]
		g.Items = append(g.Items, views.NavQueueItem{Label: label, Title: it.Title, URL: it.TitleURL, Meta: meta})
	}
	// The issues assigned to the viewer follow the reviews, in the room
	// the reviews leave.
	show := assigned[:min(len(assigned), max(navQueueMax-len(shown), 3))]
	q.More += len(assigned) - len(show)
	if len(show) > 0 {
		g := views.NavQueueGroup{Reason: views.NavQueueIssues, Label: "Assigned issues"}
		for _, a := range show {
			rec := recs[a.RepoID]
			g.Items = append(g.Items, views.NavQueueItem{Label: a.Ref, Title: a.Title, URL: issues.IssuePath(rec, a.Ref),
				Meta: rec.QualifiedName()})
		}
		q.Groups = append(q.Groups, g)
	}
	return q
}

// handleNavQueue renders the queue popover's body from a fresh evaluation,
// plus the badge out of band so the count matches what the viewer sees.
func (s *Server) handleNavQueue(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navViewer(w, r)
	if !ok {
		return
	}
	e := s.evaluateViewerQueue(r.Context(), viewer)
	recs := map[string]registry.Repo{}
	for _, rec := range s.sortedHydratedRepos(r.Context()) {
		recs[rec.ID] = rec
	}
	writeNavFragment(w, r, views.NavQueueBody(buildNavQueue(viewer, e.items, e.issues, recs)))
}

// handleNavQueueCount renders the queue badge: from a fresh cached
// evaluation when there is one, else from a new one.
func (s *Server) handleNavQueueCount(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navViewer(w, r)
	if !ok {
		return
	}
	n, cached := s.cachedQueueCount(viewer)
	if !cached {
		n = s.evaluateViewerQueue(r.Context(), viewer).count()
	}
	writeNavFragment(w, r, views.NavQueueCount(n))
}
