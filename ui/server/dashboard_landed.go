package server

import (
	"context"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Reviews view's Landed filter: stacks in the viewer's working set
// that landed recently. The open-stack evaluation only carries open
// reviews, so landings come from the navbar search's per-repo review index
// (loadNavReviewIndex), which is cached on a fingerprint of the review
// refs: a warm repo costs one for-each-ref.

// dashboardLandedWindow is how far back the Landed filter looks.
const dashboardLandedWindow = 14 * 24 * time.Hour

// landedStack is one branch's reviews that landed within the window, in
// landing order.
type landedStack struct {
	Branch  string
	Author  string // the first landed review's author ULID
	Reviews []navReviewEntry
	At      time.Time // the newest landing
}

// loadDashboardLanded lists each repo's recently landed stacks, keyed by
// qualified name, reading the repos concurrently. A repo whose index can't
// be read is logged and left out.
func (s *Server) loadDashboardLanded(ctx context.Context, recs []registry.Repo, now time.Time) map[string][]landedStack {
	out := map[string][]landedStack{}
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
				log.WarnContext(gctx, "dashboard landed reviews", "repo", rec.QualifiedName(), "err", err)
				return nil
			}
			if stacks := recentLandedStacks(idx, now); len(stacks) > 0 {
				mu.Lock()
				out[rec.QualifiedName()] = stacks
				mu.Unlock()
			}
			return nil
		})
	}
	_ = g.Wait()
	return out
}

// recentLandedStacks groups the reviews in idx that landed within the
// window by branch, oldest landing first within a stack.
func recentLandedStacks(idx []navReviewEntry, now time.Time) []landedStack {
	byBranch := map[string]*landedStack{}
	var order []string
	for _, e := range idx {
		if e.Status != store.StatusLanded || e.LandedAt.IsZero() || now.Sub(e.LandedAt) > dashboardLandedWindow {
			continue
		}
		st := byBranch[e.Branch]
		if st == nil {
			st = &landedStack{Branch: e.Branch}
			byBranch[e.Branch] = st
			order = append(order, e.Branch)
		}
		st.Reviews = append(st.Reviews, e)
		if e.LandedAt.After(st.At) {
			st.At = e.LandedAt
		}
	}
	out := make([]landedStack, 0, len(order))
	for _, b := range order {
		st := byBranch[b]
		sort.SliceStable(st.Reviews, func(i, j int) bool {
			a, c := st.Reviews[i], st.Reviews[j]
			if !a.LandedAt.Equal(c.LandedAt) {
				return a.LandedAt.Before(c.LandedAt)
			}
			return a.num < c.num
		})
		st.Author = st.Reviews[0].Author
		out = append(out, *st)
	}
	return out
}

// landedStackGroup is a recently landed stack as its row's chip and the
// closed stack card read it: its reviews in landing order, when the last
// one landed, the branch it landed into (the repo's default branch for a
// review that predates stack bases), and the description's opening.
func landedStackGroup(rec *registry.Repo, l landedStack, now time.Time) views.RepoHomeBranchGroup {
	g := views.RepoHomeBranchGroup{BranchName: l.Branch, Active: true, Closed: views.StacksStateLanded}
	for _, r := range l.Reviews {
		g.Reviews = append(g.Reviews, views.RepoHomeReview{
			ReviewID: r.ReviewID, Title: r.Title, URL: dashboardReviewURL(rec, r.ReviewID), Status: r.Status,
			PRNumber: r.PRNumber,
		})
	}
	if n := len(l.Reviews); n > 0 {
		last := l.Reviews[n-1]
		g.Base, g.Description = last.BaseBranch, last.Summary
	}
	if g.Base == "" {
		g.Base = rec.BaseBranch()
	}
	if !l.At.IsZero() {
		g.LastActivity = relativeTimeShortAt(l.At, now)
	}
	return g
}
