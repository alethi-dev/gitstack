package server

import (
	"context"
	"net/url"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/pins"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Pinned repositories: up to six repos a user picks on their dashboard,
// shown there as tiles above the table and on their home to visitors. A
// tile's status line is the repo's most recently landed review, or, on the
// owner's own dashboard, the open stack that needs them most, read from the
// dashboard's stack evaluation (evaluateDashboardRepo).

// PinStore is the pinned-repo lists (pins.Store): each namespace's repo
// ids in pin order.
type PinStore interface {
	List(ctx context.Context, ns string) ([]string, error)
	Set(ctx context.Context, ns string, repoIDs []string, now time.Time) error
}

// pinAttentionStatuses are the stack statuses that put a stack on its
// tile's status line, most urgent first. A stack that waits only on others
// (in review, CI running) never does.
var pinAttentionStatuses = map[string]bool{
	stackStatusNeedsYou: true,
	stackStatusFailing:  true,
	stackStatusReady:    true,
}

// pinIDs is ns's pinned repo ids in pin order; none when pins are not
// wired or cannot be read (logged), so a bad read only hides the section.
func (s *Server) pinIDs(ctx context.Context, ns string) []string {
	if s.opts.Pins == nil {
		return nil
	}
	ids, err := s.opts.Pins.List(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "pinned repos", "ns", ns, "err", err)
		return nil
	}
	return ids
}

// pinnedRecs resolves ids against recs, the repos the page may show, in
// pin order. An id naming no repo in recs (one the viewer cannot read, or
// that is no longer pinnable) is dropped.
func pinnedRecs(ids []string, recs []registry.Repo) []registry.Repo {
	byID := make(map[string]*registry.Repo, len(recs))
	for i := range recs {
		byID[recs[i].ID] = &recs[i]
	}
	out := make([]registry.Repo, 0, len(ids))
	for _, id := range ids {
		if rec, ok := byID[id]; ok {
			out = append(out, *rec)
		}
	}
	return out
}

// pinAttention picks the open stack an owner's tile leads with: the first
// in chip order (evaluateDashboardRepo sorts by status rank, then the most
// recently updated) whose status needs them. Chip order already ranks
// needs your review over CI failing over ready to land.
func pinAttention(stacks []stackView) (stackView, bool) {
	for _, st := range stacks {
		if pinAttentionStatuses[st.Status] && len(st.Entries) > 0 {
			return st, true
		}
	}
	return stackView{}, false
}

// lastLanded is the review in idx that landed last; a stack landed in one
// batch shares one time, and its top (the highest number) wins.
func lastLanded(idx []navReviewEntry) (navReviewEntry, bool) {
	var best navReviewEntry
	found := false
	for _, e := range idx {
		if e.Status != store.StatusLanded || e.LandedAt.IsZero() {
			continue
		}
		if !found || e.LandedAt.After(best.LandedAt) || (e.LandedAt.Equal(best.LandedAt) && e.num > best.num) {
			best, found = e, true
		}
	}
	return best, found
}

// pinnedTile builds rec's tile for a page in namespace pageNS. facts give
// the open review count and last push (nil leaves them empty); landed and
// attention are its status line's candidates.
func pinnedTile(rec *registry.Repo, pageNS string, facts *repoFacts, landed *navReviewEntry, attention *stackView, now time.Time) views.PinnedTile {
	t := views.PinnedTile{
		Name:    rec.Name,
		URL:     "/" + rec.Namespace + "/" + rec.Name,
		Private: rec.Visibility == registry.VisibilityPrivate,
		Stars:   githubRepoStars(rec.GitHubLink),
	}
	if rec.Namespace != pageNS {
		t.Name = rec.QualifiedName()
	}
	if facts != nil {
		for _, st := range facts.Stacks {
			t.OpenReviews += len(st.Reviews)
		}
		if !facts.LastPush.IsZero() {
			t.LastPush = agoLabel(facts.LastPush, now)
			t.LastPushTitle = facts.LastPush.UTC().Format("2006-01-02 15:04 UTC")
		}
	}
	if attention != nil {
		t.Attention = &views.PinnedAttention{
			Stack:  dashboardStackGroup(*attention, now),
			Status: attention.Status,
			URL:    attention.URL,
		}
	}
	if landed != nil {
		t.Landed = &views.PinnedLanded{
			Review: views.RepoHomeReview{
				ReviewID: landed.ReviewID, Title: landed.Title, Status: landed.Status,
				URL: dashboardReviewURL(rec, landed.ReviewID), PRNumber: landed.PRNumber,
			},
			Age:      relativeTimeShortAt(landed.LandedAt, now),
			AgeTitle: landed.LandedAt.UTC().Format("2006-01-02 15:04 UTC"),
		}
	}
	return t
}

// pinnedTiles builds the tiles for recs (already resolved and in pin
// order) on a page in namespace pageNS. facts holds each repo's facts by
// qualified name; a repo missing from it is read here. stacks is the
// owner's evaluated open stacks by qualified name, nil for a visitor.
// Each repo's landings come from its cached review index, read
// concurrently; one that cannot be read shows no landing.
func (s *Server) pinnedTiles(ctx context.Context, pageNS string, recs []registry.Repo, facts map[string]*repoFacts, stacks map[string][]stackView, now time.Time) []views.PinnedTile {
	if len(recs) == 0 {
		return nil
	}
	var missing []registry.Repo
	for _, rec := range recs {
		if facts[rec.QualifiedName()] == nil {
			missing = append(missing, rec)
		}
	}
	if len(missing) > 0 {
		read := s.loadRepoFactsAll(ctx, missing)
		merged := make(map[string]*repoFacts, len(facts)+len(read))
		for k, v := range facts {
			merged[k] = v
		}
		for k, v := range read {
			merged[k] = v
		}
		facts = merged
	}
	landed := make([]*navReviewEntry, len(recs))
	var mu sync.Mutex
	versions := s.navReviewIndexVersions(ctx, recs)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(dashboardRepoParallelism)
	for i := range recs {
		rec := recs[i]
		version := versionAt(versions, i)
		g.Go(func() error {
			idx, err := s.loadNavReviewIndex(gctx, rec.RepoID(), version)
			if err != nil {
				log.WarnContext(gctx, "pinned repo landings", "repo", rec.QualifiedName(), "err", err)
				return nil
			}
			if e, ok := lastLanded(idx); ok {
				mu.Lock()
				landed[i] = &e
				mu.Unlock()
			}
			return nil
		})
	}
	_ = g.Wait()
	tiles := make([]views.PinnedTile, 0, len(recs))
	for i := range recs {
		rec := &recs[i]
		var attention *stackView
		if st, ok := pinAttention(stacks[rec.QualifiedName()]); ok {
			attention = &st
		}
		tiles = append(tiles, pinnedTile(rec, pageNS, facts[rec.QualifiedName()], landed[i], attention, now))
	}
	return tiles
}

// pinsAction is where the owner of namespace ns saves their pins.
func pinsAction(ns string) string {
	return "/" + url.PathEscape(ns) + "/-/pins"
}

// ownerPinnedSection is the dashboard's pinned section for the owner of
// namespace ns: entries are the repos they may pin (the dashboard's home
// repos, with their facts), stacks their evaluated open stacks by
// qualified name. With demo, the controls render inert.
func (s *Server) ownerPinnedSection(ctx context.Context, ns string, entries []dashboardRepoEntry, stacks map[string][]stackView, demo bool, now time.Time) views.PinnedSection {
	recs := make([]registry.Repo, len(entries))
	facts := make(map[string]*repoFacts, len(entries))
	for i, e := range entries {
		recs[i] = e.Rec
		if e.Facts != nil {
			facts[e.Rec.QualifiedName()] = e.Facts
		}
	}
	pinned := pinnedRecs(s.pinIDs(ctx, ns), recs)
	return views.PinnedSection{
		Tiles:   s.pinnedTiles(ctx, ns, pinned, facts, stacks, now),
		Owner:   true,
		Demo:    demo,
		Action:  pinsAction(ns),
		Choices: pinChoices(entries, pinned, ns),
		Max:     pins.Max,
	}
}

// visitorPinnedTiles is owner's pinned repositories as viewer (nil for a
// signed-out visitor) sees them on owner's home: the pins still among the
// repos owner may pin, less any viewer cannot read, in pin order. No pins
// to show is none.
func (s *Server) visitorPinnedTiles(ctx context.Context, owner, viewer *users.User, all []registry.Repo) []views.PinnedTile {
	ids := s.pinIDs(ctx, owner.Handle)
	if len(ids) == 0 {
		return nil
	}
	var visible []registry.Repo
	for _, rec := range withContributed(all, dashboardHomeRepos(all, owner, s.dashboardNamespaces(ctx, owner)), s.contributedRepos(ctx, all, owner)) {
		if authz.CanRead(viewer, &rec) {
			visible = append(visible, rec)
		}
	}
	return s.pinnedTiles(ctx, owner.Handle, pinnedRecs(ids, visible), nil, nil, time.Now())
}

// pinChoices lists the Customize popover's rows from the owner's pinnable
// repos: the pinned ones first in pin order, then the rest by last push,
// newest first (entries' order is by name, so ties stay by name).
func pinChoices(entries []dashboardRepoEntry, pinned []registry.Repo, pageNS string) []views.PinChoice {
	choice := func(rec *registry.Repo, on bool) views.PinChoice {
		name := rec.Name
		if rec.Namespace != pageNS {
			name = rec.QualifiedName()
		}
		return views.PinChoice{
			ID: rec.ID, Name: name, Private: rec.Visibility == registry.VisibilityPrivate,
			Stars: githubRepoStars(rec.GitHubLink), Pinned: on,
		}
	}
	out := make([]views.PinChoice, 0, len(entries))
	isPinned := make(map[string]bool, len(pinned))
	for i := range pinned {
		isPinned[pinned[i].ID] = true
		out = append(out, choice(&pinned[i], true))
	}
	rest := make([]dashboardRepoEntry, 0, len(entries))
	for _, e := range entries {
		if !isPinned[e.Rec.ID] {
			rest = append(rest, e)
		}
	}
	sortEntriesByPush(rest)
	for i := range rest {
		out = append(out, choice(&rest[i].Rec, false))
	}
	return out
}

// sortEntriesByPush orders entries by last push, newest first, keeping
// their order among equal times.
func sortEntriesByPush(entries []dashboardRepoEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].LastPush.After(entries[j].LastPush)
	})
}
