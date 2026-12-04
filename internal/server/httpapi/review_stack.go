package httpapi

import (
	"context"
	"net/url"
	"sync"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// reviewStack is the stack of one review for LiveReviewAggregate: it
// reads every review of the branch (closed ones too) for store.StackIDs.
// A review's stack id never changes while it stays on its branch, so the
// answers are kept in s.stackIDs: one branch read caches the stack id of
// every review on it. nil, logged, when the branch cannot be read.
func (s *Server) reviewStack(ctx context.Context, rec *registry.Repo, reviewID, branch, base string) *aggregate.Stack {
	if rec == nil || reviewID == "" {
		return nil
	}
	key := rec.ID + "\x00" + reviewID + "\x00" + branch
	id, ok := s.stackIDs.get(key)
	if !ok {
		recs, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Branch: branch})
		if err != nil {
			log.WarnContext(ctx, "review stack", "review_id", reviewID, "err", err)
			return nil
		}
		revs := make([]*store.Review, len(recs))
		for i := range recs {
			revs[i] = &recs[i].Review
		}
		ids := store.StackIDs(revs)
		for rid, sid := range ids {
			s.stackIDs.put(rec.ID+"\x00"+rid+"\x00"+branch, sid)
		}
		if id = ids[reviewID]; id == "" {
			return nil
		}
	}
	return s.stackRef(rec, &store.Review{ReviewID: reviewID, BranchName: branch, BaseBranch: base}, id)
}

// stackRef is the API's name for rv's stack, whose id store.StackIDs gave.
// The base is the review's base branch, or the repo's default branch on a
// record that names none. The URL is the branch page, absolute under the
// server's public URL, or a path on a server that has none configured; it
// never depends on the request, so the review page's seeded aggregate and
// the API's agree.
func (s *Server) stackRef(rec *registry.Repo, rv *store.Review, id string) *aggregate.Stack {
	if id == "" {
		return nil
	}
	base := rv.BaseBranch
	if base == "" {
		base = rec.BaseBranch()
	}
	origin := ""
	if s.cfg != nil {
		origin = s.cfg.PublicURL
	}
	page := "/branches/" + url.PathEscape(rv.BranchName)
	if refs.IsLaneKey(rv.BranchName) && rv.ReviewID != "" {
		// A lane has no branch page: its review's page shows the stack.
		page = "/reviews/" + url.PathEscape(rv.ReviewID)
	}
	return &aggregate.Stack{
		ID:     id,
		Branch: rv.BranchName,
		Base:   base,
		URL:    origin + "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + page,
	}
}

// stackIDCacheMax bounds a stackIDCache; past it the cache starts over.
const stackIDCacheMax = 4096

// stackIDCache holds the stack id of reviews by repo, review and branch.
// The zero value is ready to use.
type stackIDCache struct {
	mu sync.Mutex
	m  map[string]string
}

func (c *stackIDCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, ok := c.m[key]
	return id, ok
}

func (c *stackIDCache) put(key, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= stackIDCacheMax {
		c.m = map[string]string{}
	}
	c.m[key] = id
}
