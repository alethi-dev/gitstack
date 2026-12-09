package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Short-TTL memoization of the per-namespace tier resolutions apiRateBudget
// performs. Without it, every token-credentialed /api/v1 request pays
// resolver.Effective -- two database reads plus an optional grace-row read --
// once GITSTACK_PLAN_ENFORCE flips on, and token traffic (the gs CLI, agent
// tokens) is exactly the high-frequency surface the limiter covers.
//
// The cache sits at the apiRateBudget seam ONLY. accountRateLimiter stays
// tier-agnostic (rate and burst are supplied per call), and the other plan
// gates (syncQuotaExceeded, the count caps) keep resolving per check: they
// fire on rare mutations, not on every API request, and a cached answer at a
// WIDENING gate would be a new place for the invalidation bugs the storage
// and members caches had to pay down.

const (
	// apiEntCacheTTL bounds how stale a cached budget can be. 30s is the
	// conservative end of the issue's 30-60s range: a tier change taking up
	// to half a minute to reflect in a RATE LIMIT is harmless (it is not an
	// access decision), and all three plan-write seams invalidate eagerly
	// anyway (handleAdminSetPlan, the Stripe webhook applier via its
	// plan-changed sink, and the grace-expiry sweeper in billing_sweep.go),
	// so the TTL is the backstop, not the primary path.
	apiEntCacheTTL = 30 * time.Second
	// apiEntCacheMaxKeys bounds the cache map -- same hygiene as the
	// limiter's own rateLimitMaxKeys, and the same value: one entry per
	// namespace an active token-credentialed account draws its rate from
	// (its own, plus its orgs, which members share).
	apiEntCacheMaxKeys = 10000
)

// entCache is a bounded TTL map of plan-owner handle (a user's personal
// namespace or an org) -> resolved entitlements. All methods are safe for concurrent use and nil-receiver
// safe (a nil cache never hits and never stores), so partially wired test
// servers built as struct literals keep working.
//
// CONCURRENCY IS PROPORTIONATE TO THE STAKES, deliberately. A resolve that
// started before a plan write can Put its pre-write answer just after the
// write's Invalidate, pinning the old budget for at most one TTL. That
// bounded-staleness race is accepted here rather than guarded with
// generations: this value feeds a rate limit, not an access decision, and
// the storage cache's generation guard shows what over-clever invalidation
// costs. Do not add generation counters without a stronger reason than this
// cache has.
type entCache struct {
	now func() time.Time
	ttl time.Duration

	mu      sync.Mutex
	entries map[string]entCacheEntry
}

type entCacheEntry struct {
	ent     plans.Entitlements
	expires time.Time
}

func newEntCache(now func() time.Time, ttl time.Duration) *entCache {
	return &entCache{now: now, ttl: ttl, entries: map[string]entCacheEntry{}}
}

// Get returns the cached entitlements for key, reporting a miss for an
// absent or expired entry (expired entries are reaped on the way out).
func (c *entCache) Get(key string) (plans.Entitlements, bool) {
	if c == nil {
		return plans.Entitlements{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return plans.Entitlements{}, false
	}
	if c.now().After(e.expires) {
		delete(c.entries, key)
		return plans.Entitlements{}, false
	}
	return e.ent, true
}

// Put stores key's entitlements for one TTL, evicting expired entries (and,
// at the cap, the soonest-expiring live one) so the map stays bounded --
// the entCache analogue of the rate limiters' bucket eviction (tokenBuckets).
func (c *entCache) Put(key string, ent plans.Entitlements) {
	if c == nil {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok && len(c.entries) >= apiEntCacheMaxKeys {
		evictSoonestExpiring(c.entries, now)
	}
	c.entries[key] = entCacheEntry{ent: ent, expires: now.Add(c.ttl)}
}

// Invalidate drops key's entry so the next lookup re-resolves. Called by the
// plan-write seams: handleAdminSetPlan and handleAdminClearPlan (the manual
// path), the Stripe webhook applier's plan-changed sink (which the periodic
// reconcile's writes go through too), and the grace-expiry sweeper
// (billing_sweep.go). key is the plan owner, a user or an org handle; an
// org's entry is shared by all its members (see apiEntitlements).
func (c *entCache) Invalidate(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// evictSoonestExpiring reaps every expired entry and, if the map is still at
// the cap, the live entry closest to expiry. Caller holds the lock.
func evictSoonestExpiring(entries map[string]entCacheEntry, now time.Time) {
	victim := ""
	var victimAt time.Time
	for k, e := range entries {
		if now.After(e.expires) {
			delete(entries, k)
			continue
		}
		if victim == "" || e.expires.Before(victimAt) {
			victim, victimAt = k, e.expires
		}
	}
	if len(entries) >= apiEntCacheMaxKeys && victim != "" {
		delete(entries, victim)
	}
}

// apiEntitlements is the account's API rate entitlement: the most generous
// APIRequestsPerMinute among its plan identities, which are its personal
// namespace (u.Handle) and every org it is a member of (u.OrgMemberships,
// any role). Unlimited beats any number. Without the orgs, a member of a
// paying Pro org (or a comped Enterprise org) whose personal account is free
// would be held to Free's 60/min on every CLI call they make for that org.
//
// CACHING IS PER NAMESPACE, not per account, and that is what keeps every
// invalidation seam simple:
//
//   - A plan write invalidates the plan owner's handle (a user or an org),
//     which is exactly the key its entry lives under. An org's plan change
//     therefore reaches every member on their next request, with no member
//     fan-out at the write seams.
//   - Membership is not cached at all: the auth middleware loads
//     u.OrgMemberships fresh on every request (withOrgMemberships), so a
//     join, leave, or removal changes the set consulted here on the very
//     next request.
//
// THE FAILURE DIRECTION IS PRESERVED, twice over:
//
//   - Fail-toward-free: a namespace whose tier cannot be resolved contributes
//     free-shaped entitlements (Effective degrades to TierFree), never
//     unlimited and never zero, so a failed read can only LOWER the best
//     answer, never raise it.
//   - Errors are never cached: entitlementsForDisplay's second return is
//     false when the tier could not actually be READ (Effective.TierUnknown),
//     and only a read answer is Put. A transient DB error therefore throttles
//     this one request and the next request re-resolves, instead of pinning
//     the degraded budget for a whole TTL.
//
// Effective-plan semantics (grace windows and the like) are whatever
// entitlementsForDisplay gives each namespace, the same resolution the
// personal tier always used.
func (s *Server) apiEntitlements(ctx context.Context, u *users.User) plans.Entitlements {
	best := s.namespaceAPIEntitlements(ctx, u.Handle)
	for org := range u.OrgMemberships {
		if best.APIRequestsPerMinute == plans.Unlimited {
			break
		}
		if ent := s.namespaceAPIEntitlements(ctx, org); moreAPIRequests(ent, best) {
			best = ent
		}
	}
	return best
}

// namespaceAPIEntitlements is one namespace's entitlements behind the
// short-TTL cache, keyed by the plan owner handle the plan-write seams
// invalidate by.
func (s *Server) namespaceAPIEntitlements(ctx context.Context, ns string) plans.Entitlements {
	if ent, ok := s.apiEntCache.Get(ns); ok {
		return ent
	}
	ent, read := s.entitlementsForDisplay(ctx, ns)
	if read {
		s.apiEntCache.Put(ns, ent)
	}
	return ent
}

// moreAPIRequests reports whether a grants a more generous API rate than b.
// Unlimited is the most generous of all.
func moreAPIRequests(a, b plans.Entitlements) bool {
	if b.APIRequestsPerMinute == plans.Unlimited {
		return false
	}
	return a.APIRequestsPerMinute == plans.Unlimited || a.APIRequestsPerMinute > b.APIRequestsPerMinute
}

// InvalidatePlanEntitlements drops any cached API-rate entitlements for a
// plan owner handle. Exposed for the serve node to wire as the Stripe
// webhook applier's plan-changed sink (billing.Applier.WithPlanChanged), the
// same method-value pattern as RecordAuditAs -- the applier writes plans
// deep inside billing and cannot see this cache otherwise. The grace-expiry
// sweeper (billingSweepOnce) passes the same method value into
// billingSweepOnceWith as its planChanged sink.
func (s *Server) InvalidatePlanEntitlements(handle string) {
	s.apiEntCache.Invalidate(handle)
}
