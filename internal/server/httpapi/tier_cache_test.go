package httpapi

// Tests for the apiRateBudget tier-resolution cache (#244): resolver
// hit/miss accounting against an instrumented state source, TTL expiry,
// invalidation from the manual plan-write seam, the fail-toward-free error
// path staying UNCACHED, and the cache map bound. The behavioral limiter
// tests (api_ratelimit_test.go) are untouched: they pin what the middleware
// does, not how the budget is looked up.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// countingState wraps a billing.StateSource and counts its reads --
// resolver.Effective performs exactly one per resolve, so the count is "how
// many times the budget actually hit the resolver". fail scripts a
// transient store outage: the read errors, which Effective reports as
// TierUnknown (the not-actually-read signal apiEntitlements keys off).
type countingState struct {
	inner    billing.StateSource
	resolves int
	fail     bool
}

func (c *countingState) PlanState(ctx context.Context, ns string) (billing.PlanState, error) {
	c.resolves++
	if c.fail {
		return billing.PlanState{}, errors.New("plan store unavailable")
	}
	return c.inner.PlanState(ctx, ns)
}

// tierCacheServer is a plan-enforcing server (alice seeded) whose resolver
// runs through a counting state source and whose entitlement cache runs on
// a controllable clock.
func tierCacheServer(t *testing.T) (*Server, *countingState, *time.Time) {
	t.Helper()
	srv, _ := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	enforcePlans(t, srv)
	cp := &countingState{inner: billing.NewStore(srv.sqlDB)}
	srv.resolver = billing.NewResolver(cp, true)
	clk := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	srv.apiEntCache = newEntCache(func() time.Time { return clk }, apiEntCacheTTL)
	return srv, cp, &clk
}

// budgetRequest builds the token-credentialed request shape apiRateBudget
// reads: an authenticated user plus the bearer auth-via marker.
func budgetRequest(t *testing.T, srv *Server, handle string) *http.Request {
	t.Helper()
	u, ok := srv.users.ByHandle(context.Background(), handle)
	if !ok {
		t.Fatalf("user %q missing", handle)
	}
	u = srv.withOrgMemberships(context.Background(), u) // what the auth middleware does per request
	r := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	ctx := context.WithValue(r.Context(), ctxKeyUser, u)
	ctx = context.WithValue(ctx, ctxKeyAuthVia, "bearer")
	return r.WithContext(ctx)
}

// A second budget lookup within the TTL never hits the resolver; expiry
// re-resolves. Also pins the documented bounded staleness: a plan write
// that bypasses both invalidation seams (a raw store write here) is visible
// only after the TTL.
func TestAPIRateBudgetCachesResolutionWithinTTL(t *testing.T) {
	t.Parallel()
	srv, cp, clk := tierCacheServer(t)
	free := plans.For(plans.TierFree).APIRequestsPerMinute
	pro := plans.For(plans.TierPro).APIRequestsPerMinute

	per, key, limited := srv.apiRateBudget(budgetRequest(t, srv, "alice"))
	if !limited || per != free {
		t.Fatalf("first budget = (%d, %v); want free's %d, limited", per, limited, free)
	}
	if key == "" {
		t.Fatal("budget key empty; the bucket key must survive the cache")
	}
	if cp.resolves != 1 {
		t.Fatalf("resolves after first lookup = %d; want 1", cp.resolves)
	}

	if per, _, _ = srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
		t.Fatalf("second budget = %d; want free's %d", per, free)
	}
	if cp.resolves != 1 {
		t.Fatalf("resolves after cached lookup = %d; want 1 (within TTL the resolver must not be hit)", cp.resolves)
	}

	// A direct store write (no invalidation seam) stays invisible until the
	// TTL: the accepted bounded staleness for a rate limit.
	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	if per, _, _ = srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
		t.Fatalf("mid-TTL budget = %d; want free's %d still cached", per, free)
	}

	*clk = clk.Add(apiEntCacheTTL + time.Second)
	if per, _, _ = srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != pro {
		t.Fatalf("post-TTL budget = %d; want pro's %d", per, pro)
	}
	if cp.resolves != 2 {
		t.Fatalf("resolves after TTL expiry = %d; want 2", cp.resolves)
	}
}

// The manual plan-write seam (PUT /admin/namespaces/{ns}/plan) invalidates
// the account's entry: the very next budget re-resolves at the new tier,
// with no TTL wait.
func TestAdminSetPlanInvalidatesBudgetCache(t *testing.T) {
	t.Parallel()
	srv, cp, _ := tierCacheServer(t)
	free := plans.For(plans.TierFree).APIRequestsPerMinute
	pro := plans.For(plans.TierPro).APIRequestsPerMinute

	if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
		t.Fatalf("primed budget = %d; want free's %d", per, free)
	}
	if cp.resolves != 1 {
		t.Fatalf("resolves after priming = %d; want 1", cp.resolves)
	}

	r := httptest.NewRequest(http.MethodPut, "/api/v1/admin/namespaces/alice/plan",
		strings.NewReader(`{"tier":"pro"}`))
	r = withURLParam(r, "ns", "alice")
	w := httptest.NewRecorder()
	srv.handleAdminSetPlan(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("admin set plan = %d, body %s", w.Code, w.Body.String())
	}

	if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != pro {
		t.Fatalf("post-invalidation budget = %d; want pro's %d immediately (no TTL wait)", per, pro)
	}
	if cp.resolves != 2 {
		t.Fatalf("resolves after invalidation = %d; want 2 (the entry must have been dropped)", cp.resolves)
	}
}

// The clear seam (DELETE /admin/namespaces/{ns}/plan) invalidates too: a
// retired comp stops raising the account's budget on its next request.
func TestAdminClearPlanInvalidatesBudgetCache(t *testing.T) {
	t.Parallel()
	srv, cp, _ := tierCacheServer(t)
	free := plans.For(plans.TierFree).APIRequestsPerMinute
	pro := plans.For(plans.TierPro).APIRequestsPerMinute
	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != pro {
		t.Fatalf("primed budget = %d; want pro's %d", per, pro)
	}

	r := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/namespaces/alice/plan", nil)
	r = withURLParam(r, "ns", "alice")
	w := httptest.NewRecorder()
	srv.handleAdminClearPlan(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("admin clear plan = %d, body %s", w.Code, w.Body.String())
	}

	if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
		t.Fatalf("post-clear budget = %d; want free's %d immediately (no TTL wait)", per, free)
	}
	if cp.resolves != 2 {
		t.Fatalf("resolves after clear = %d; want 2 (the entry must have been dropped)", cp.resolves)
	}
}

// A resolver failure budgets at FREE's rate (fail-toward-free: never
// unlimited, never zero) and is NOT cached: the next request re-resolves,
// so one transient DB error degrades one request, not a whole TTL -- and
// recovery is immediate.
func TestAPIRateBudgetResolverErrorFreeRateUncached(t *testing.T) {
	t.Parallel()
	srv, cp, _ := tierCacheServer(t)
	free := plans.For(plans.TierFree).APIRequestsPerMinute
	pro := plans.For(plans.TierPro).APIRequestsPerMinute
	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}

	cp.fail = true
	per, _, limited := srv.apiRateBudget(budgetRequest(t, srv, "alice"))
	if !limited || per != free {
		t.Fatalf("failing-resolver budget = (%d, %v); want free's %d, limited (fail-toward-free)", per, limited, free)
	}
	if per, _, _ = srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
		t.Fatalf("second failing budget = %d; want free's %d", per, free)
	}
	if cp.resolves != 2 {
		t.Fatalf("resolves under failure = %d; want 2 (an error result must NOT be cached)", cp.resolves)
	}

	cp.fail = false
	if per, _, _ = srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != pro {
		t.Fatalf("healed budget = %d; want pro's %d with no TTL wait", per, pro)
	}
	if cp.resolves != 3 {
		t.Fatalf("resolves after healing = %d; want 3", cp.resolves)
	}
}

// The cache map is bounded like the limiter's bucket map: at the cap the
// soonest-expiring entry is evicted, and expired entries are reaped.
func TestEntCacheMapIsBounded(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	c := newEntCache(func() time.Time { return clk }, apiEntCacheTTL)
	for i := 0; i < apiEntCacheMaxKeys+500; i++ {
		c.Put(fmt.Sprintf("acct-%d", i), plans.Entitlements{})
		clk = clk.Add(time.Millisecond)
	}
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	if n > apiEntCacheMaxKeys {
		t.Fatalf("cache map grew to %d; cap is %d", n, apiEntCacheMaxKeys)
	}

	// Everything is expired after a TTL of idleness; the next Put at the cap
	// reaps the lot rather than evicting one victim.
	clk = clk.Add(apiEntCacheTTL + time.Second)
	c.Put("fresh", plans.Entitlements{})
	c.mu.Lock()
	n = len(c.entries)
	c.mu.Unlock()
	if n != 1 {
		t.Fatalf("cache holds %d entries after full expiry + one Put; want 1", n)
	}

	// Get reaps an expired entry and reports a miss.
	clk = clk.Add(apiEntCacheTTL + time.Second)
	if _, ok := c.Get("fresh"); ok {
		t.Fatal("expired entry served as a hit")
	}
	c.mu.Lock()
	_, still := c.entries["fresh"]
	c.mu.Unlock()
	if still {
		t.Fatal("expired entry not reaped by Get")
	}
}

// A nil cache never hits, never stores, and never panics -- struct-literal
// test servers exercise handlers that touch it (handleAdminSetPlan).
func TestEntCacheNilReceiverSafe(t *testing.T) {
	t.Parallel()
	var c *entCache
	if _, ok := c.Get("alice"); ok {
		t.Fatal("nil cache reported a hit")
	}
	c.Put("alice", plans.Entitlements{})
	c.Invalidate("alice")
}

// orgRateServer is tierCacheServer plus an org-member store, with alice a
// plain member of each org in tiers (created at that tier; free creates a
// manual free row, which reads the same as no row here).
func orgRateServer(t *testing.T, tiers map[string]plans.Tier) (*Server, registry.OrgMemberStore) {
	t.Helper()
	srv, _, _ := tierCacheServer(t)
	oms := registry.NewOrgMemberSQLiteStore(srv.sqlDB)
	srv.WithOrgMembers(oms)
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	ctx := context.Background()
	for org, tier := range tiers {
		if err := db.New(srv.sqlDB).InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{
			Handle: org, CreatedByULID: alice.ULID, CreatedAt: "t",
		}); err != nil {
			t.Fatalf("InsertOrgNamespace(%s): %v", org, err)
		}
		if err := oms.Upsert(ctx, registry.OrgMember{OrgHandle: org, UserULID: alice.ULID, Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
			t.Fatalf("Upsert member %s: %v", org, err)
		}
		if err := srv.plans.Set(ctx, org, tier); err != nil {
			t.Fatalf("set %s plan: %v", org, err)
		}
	}
	return srv, oms
}

// The API rate follows the best plan among the account's personal namespace
// and every org it belongs to: a free account in a Pro org gets Pro's rate,
// in an Enterprise org no limit, and across several orgs the most generous
// wins.
func TestAPIRateBudgetBestTierAcrossOrgs(t *testing.T) {
	t.Parallel()
	free := plans.For(plans.TierFree).APIRequestsPerMinute
	pro := plans.For(plans.TierPro).APIRequestsPerMinute
	for _, tc := range []struct {
		name        string
		personal    plans.Tier
		orgs        map[string]plans.Tier
		wantPer     int
		wantLimited bool
	}{
		{"free account, no orgs", plans.TierFree, nil, free, true},
		{"free account in a pro org", plans.TierFree, map[string]plans.Tier{"acme": plans.TierPro}, pro, true},
		{"free account in a max org", plans.TierFree, map[string]plans.Tier{"acme": plans.TierMax}, 0, false},
		{"best of several orgs", plans.TierFree, map[string]plans.Tier{"acme": plans.TierFree, "beta": plans.TierPro, "gamma": plans.TierFree}, pro, true},
		{"personal beats a free org", plans.TierPro, map[string]plans.Tier{"acme": plans.TierFree}, pro, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := orgRateServer(t, tc.orgs)
			if err := srv.plans.Set(context.Background(), "alice", tc.personal); err != nil {
				t.Fatal(err)
			}
			per, _, limited := srv.apiRateBudget(budgetRequest(t, srv, "alice"))
			if per != tc.wantPer || limited != tc.wantLimited {
				t.Errorf("budget = (%d, limited=%v); want (%d, limited=%v)", per, limited, tc.wantPer, tc.wantLimited)
			}
		})
	}
}

// An org's plan change reaches its members through the org's own cache
// entry: the plan-write seam invalidates the org handle, and the member's
// next request re-resolves it with no TTL wait and no member fan-out.
// Leaving the org needs no invalidation at all, because membership is read
// fresh on every request.
func TestAPIRateBudgetOrgChangesTakeEffect(t *testing.T) {
	t.Parallel()
	free := plans.For(plans.TierFree).APIRequestsPerMinute
	pro := plans.For(plans.TierPro).APIRequestsPerMinute

	t.Run("org downgrade after invalidation", func(t *testing.T) {
		srv, _ := orgRateServer(t, map[string]plans.Tier{"acme": plans.TierPro})
		if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != pro {
			t.Fatalf("primed budget = %d; want pro's %d", per, pro)
		}
		r := httptest.NewRequest(http.MethodPut, "/api/v1/admin/namespaces/acme/plan", strings.NewReader(`{"tier":"free"}`))
		w := httptest.NewRecorder()
		srv.handleAdminSetPlan(w, withURLParam(r, "ns", "acme"))
		if w.Code != http.StatusOK {
			t.Fatalf("admin set plan = %d, body %s", w.Code, w.Body.String())
		}
		if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
			t.Fatalf("post-downgrade budget = %d; want free's %d immediately", per, free)
		}
	})

	t.Run("leaving the org", func(t *testing.T) {
		srv, oms := orgRateServer(t, map[string]plans.Tier{"acme": plans.TierPro})
		if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != pro {
			t.Fatalf("primed budget = %d; want pro's %d", per, pro)
		}
		alice, _ := srv.users.ByHandle(context.Background(), "alice")
		if err := oms.Remove(context.Background(), "acme", alice.ULID); err != nil {
			t.Fatal(err)
		}
		if per, _, _ := srv.apiRateBudget(budgetRequest(t, srv, "alice")); per != free {
			t.Fatalf("post-leave budget = %d; want free's %d immediately", per, free)
		}
	})
}
