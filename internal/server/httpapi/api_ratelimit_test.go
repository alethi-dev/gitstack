package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// ---------------------------------------------------------------------------
// Bucket math.
// ---------------------------------------------------------------------------

func TestAccountRateLimiterBurstThenRefill(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	l := newAccountRateLimiter(func() time.Time { return clk })

	// 60/min = 1/s, burst 3 for the test's sake.
	for i := 0; i < 3; i++ {
		if !l.Allow("acct-a", 1, 3) {
			t.Fatalf("request %d within burst denied", i)
		}
	}
	if l.Allow("acct-a", 1, 3) {
		t.Fatal("request over burst allowed")
	}
	if got := l.Rejected(); got != 1 {
		t.Fatalf("Rejected = %d; want 1", got)
	}
	// A different account has its own budget.
	if !l.Allow("acct-b", 1, 3) {
		t.Fatal("other account denied")
	}
	// Recovery: one second refills one token.
	clk = clk.Add(time.Second)
	if !l.Allow("acct-a", 1, 3) {
		t.Fatal("request after refill denied")
	}
	if l.Allow("acct-a", 1, 3) {
		t.Fatal("second request after single refill allowed")
	}
}

// Different keys may run at different rates through the ONE limiter; a
// tier change takes effect on the account's next request, including the
// burst clamp shrinking a downgraded account's banked balance.
func TestAccountRateLimiterPerKeyRates(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	l := newAccountRateLimiter(func() time.Time { return clk })

	// free at burst 2 and pro at burst 5 coexist.
	for i := 0; i < 2; i++ {
		if !l.Allow("free", 1, 2) {
			t.Fatalf("free request %d denied", i)
		}
	}
	if l.Allow("free", 1, 2) {
		t.Fatal("free over burst allowed")
	}
	for i := 0; i < 5; i++ {
		if !l.Allow("pro", 5, 5) {
			t.Fatalf("pro request %d denied", i)
		}
	}
	if l.Allow("pro", 5, 5) {
		t.Fatal("pro over burst allowed")
	}

	// Downgrade: after a long idle the balance clamps to the NEW burst.
	clk = clk.Add(time.Hour)
	if !l.Allow("pro", 1, 2) {
		t.Fatal("downgraded account denied its first request")
	}
	if !l.Allow("pro", 1, 2) {
		t.Fatal("downgraded account denied its second request")
	}
	if l.Allow("pro", 1, 2) {
		t.Fatal("downgraded account still holds the old tier's burst")
	}
}

func TestAccountRateLimiterKeyMapIsBounded(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	l := newAccountRateLimiter(func() time.Time { return clk })
	for i := 0; i < rateLimitMaxKeys+500; i++ {
		l.Allow(fmt.Sprintf("acct-%d", i), 1, 1)
		clk = clk.Add(time.Millisecond)
	}
	n, _ := l.buckets.Len(context.Background())
	if n > rateLimitMaxKeys+1 {
		t.Fatalf("bucket map grew to %d; cap is %d", n, rateLimitMaxKeys)
	}
}

func TestRetryAfterForRate(t *testing.T) {
	t.Parallel()
	if got := retryAfterForRate(1); got != 1 {
		t.Errorf("retryAfterForRate(1/s) = %d; want 1", got)
	}
	if got := retryAfterForRate(5); got != 1 {
		t.Errorf("retryAfterForRate(5/s) = %d; want the 1s floor", got)
	}
	if got := retryAfterForRate(0.25); got != 4 {
		t.Errorf("retryAfterForRate(0.25/s) = %d; want 4", got)
	}
}

// ---------------------------------------------------------------------------
// End-to-end enforcement through the /api/v1 tree.
// ---------------------------------------------------------------------------

// apiRateServer is a plan-enforcing server with alice (free tier) and the
// root admin seeded, whose apiLimiter runs on a controllable clock.
func apiRateServer(t *testing.T) (*Server, *httptest.Server, *time.Time) {
	t.Helper()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, adminUser()}, nil)
	enforcePlans(t, srv)
	clk := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	srv.apiLimiter = newAccountRateLimiter(func() time.Time { return clk })
	return srv, ts, &clk
}

func freeBudget(t *testing.T) int {
	t.Helper()
	n := plans.For(plans.TierFree).APIRequestsPerMinute
	if n <= 0 {
		t.Fatalf("free APIRequestsPerMinute = %d; the fixture needs a finite budget", n)
	}
	return n
}

// A token-credentialed free account is refused its budget+1th request in the
// minute, with the canonical 429 envelope and a Retry-After of one token's
// refill.
func TestAPIRateLimitRefusesOverBudgetTokenCaller(t *testing.T) {
	t.Parallel()
	_, ts, _ := apiRateServer(t)

	budget := freeBudget(t)
	for i := 0; i < budget; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("request %d = %d; want 200 within budget", i, res.StatusCode)
		}
	}
	res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over-budget status = %d; want 429", res.StatusCode)
	}
	if ra := res.Header.Get("Retry-After"); ra != "1" {
		t.Errorf("Retry-After = %q; want %q (one token refill at 60/min)", ra, "1")
	}
	body := readJSON(t, res)
	errObj, _ := body["error"].(map[string]any)
	if errObj["code"] != "rate_limited" {
		t.Errorf("error.code = %v; want rate_limited", errObj["code"])
	}
	if msg, _ := errObj["message"].(string); !strings.Contains(msg, "rate limit") {
		t.Errorf("error.message = %q; want it to name the rate limit", msg)
	}
}

// The budget refills with time: after Retry-After elapses the same account is
// admitted again.
func TestAPIRateLimitRefillsAfterRetryAfter(t *testing.T) {
	t.Parallel()
	_, ts, clk := apiRateServer(t)
	for i := 0; i < freeBudget(t); i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
	}
	res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("over-budget status = %d; want 429", res.StatusCode)
	}
	*clk = clk.Add(time.Second)
	res = doAuthGET(t, ts, "/api/v1/me", aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("post-refill status = %d; want 200", res.StatusCode)
	}
}

// Tier resolution: flipping the ACCOUNT's personal namespace to Pro widens
// the budget past free's, through the same resolver seam the other plan
// gates use.
func TestAPIRateLimitResolvesAccountTier(t *testing.T) {
	t.Parallel()
	srv, ts, _ := apiRateServer(t)
	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	over := freeBudget(t) + 5
	if pro := plans.For(plans.TierPro).APIRequestsPerMinute; pro != plans.Unlimited && over > pro {
		t.Fatalf("fixture needs free budget + 5 (%d) inside pro's %d", over, pro)
	}
	for i := 0; i < over; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("pro request %d = %d; want 200 (free's ceiling must not apply)", i, res.StatusCode)
		}
	}
}

// Enforcement off (the shipping default) is a no-op: no budget, no 429, no
// state accumulated.
func TestAPIRateLimitNoOpWhenEnforcementOff(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	if srv.planEnforced() {
		t.Fatal("fixture unexpectedly enforcing")
	}
	for i := 0; i < freeBudget(t)+5; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("request %d = %d; want 200 with enforcement off", i, res.StatusCode)
		}
	}
	if got := srv.apiLimiter.Rejected(); got != 0 {
		t.Errorf("Rejected = %d; want 0", got)
	}
}

// Site admins are staff: never limited, like every other plan gate bypass.
func TestAPIRateLimitAdminBypass(t *testing.T) {
	t.Parallel()
	_, ts, _ := apiRateServer(t)
	for i := 0; i < freeBudget(t)+5; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", adminToken)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("admin request %d = %d; want 200 (site-admin bypass)", i, res.StatusCode)
		}
	}
}

// Cookie-session (browser) traffic is exempt: the web UI's diff viewer fans
// out one request per changed file and must not drain the account's token
// pool. Also proves browser traffic does not CONSUME the pool: after a
// cookie flood the same account's token still has its full budget.
func TestAPIRateLimitCookieSessionExempt(t *testing.T) {
	t.Parallel()
	srv, ts, _ := apiRateServer(t)
	u, ok := srv.users.ByHandle(context.Background(), "alice")
	if !ok {
		t.Fatal("alice missing")
	}
	sid := "sess-rate-1"
	srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  u.ULID,
		CSRFToken: "csrf-1",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	client := ts.Client()
	for i := 0; i < freeBudget(t)+5; i++ {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/me", nil)
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("cookie request %d = %d; want 200 (browser traffic is exempt)", i, res.StatusCode)
		}
	}
	// The token pool is untouched by the cookie flood.
	res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("token request after cookie flood = %d; want 200", res.StatusCode)
	}
}

// Basic credentials are tokens too (the git-CLI shape), and share the SAME
// per-account pool as Bearer: a second credential buys no extra throughput.
func TestAPIRateLimitBasicSharesAccountPool(t *testing.T) {
	t.Parallel()
	_, ts, _ := apiRateServer(t)
	client := ts.Client()
	doBasic := func() int {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/me", nil)
		req.SetBasicAuth("alice", aliceToken)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	budget := freeBudget(t)
	// Spend most of the budget via Bearer, the rest via Basic.
	for i := 0; i < budget-1; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
	}
	if code := doBasic(); code != http.StatusOK {
		t.Fatalf("last in-budget Basic request = %d; want 200", code)
	}
	if code := doBasic(); code != http.StatusTooManyRequests {
		t.Fatalf("over-budget Basic request = %d; want 429 (one pool per account)", code)
	}
}

// The health metric rises with refusals, next to auth_rate_limited_total.
func TestAPIRateLimitRejectionCounterInHealthSnapshot(t *testing.T) {
	t.Parallel()
	srv, ts, _ := apiRateServer(t)
	for i := 0; i < freeBudget(t)+3; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
	}
	snap := srv.collectHealth(context.Background())
	if snap.APIRateLimitedTotal != 3 {
		t.Errorf("APIRateLimitedTotal = %d; want 3", snap.APIRateLimitedTotal)
	}
}

// The git smart-HTTP transport is not on the /api/v1 tree, so a token-authed
// fetch advertise never draws from (or is refused by) the account pool.
func TestAPIRateLimitDoesNotCoverGitTransport(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, []registry.Repo{{
		ID:        repotest.ID("alice", "site"),
		Namespace: "alice", Name: "site", OwnerULID: alice.ULID, CreatedAt: "t",
		Visibility: registry.VisibilityPublic, DefaultBranch: "main",
	}})
	enforcePlans(t, srv)
	// A drained pool must not matter on the git tree. The limiter's clock
	// stands still, so the pool stays drained however slowly the requests
	// run.
	clk := time.Now()
	srv.apiLimiter = newAccountRateLimiter(func() time.Time { return clk })
	for i := 0; i < freeBudget(t)+1; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
	}
	req, _ := http.NewRequest(http.MethodGet,
		ts.URL+"/alice/site.git/info/refs?service=git-upload-pack", nil)
	req.SetBasicAuth("alice", aliceToken)
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		t.Fatal("git transport request was refused by the API rate limiter; the transport is exempt")
	}
}

func TestAPIRateLimitCoversSSEEvents(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, []registry.Repo{{
		ID:        repotest.ID("alice", "site"),
		Namespace: "alice", Name: "site", OwnerULID: alice.ULID, CreatedAt: "t",
		Visibility: registry.VisibilityPublic, DefaultBranch: "main",
	}})
	enforcePlans(t, srv)
	// Drain the pool, then a token-credentialed SSE connect must be refused.
	// The limiter's clock stands still, so no token comes back while the
	// requests run, however slowly.
	clk := time.Now()
	srv.apiLimiter = newAccountRateLimiter(func() time.Time { return clk })
	for i := 0; i < freeBudget(t)+1; i++ {
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		res.Body.Close()
	}
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site/events", aliceToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("token-authed SSE connect with a drained pool must 429; the events route is deliberately under the limiter (got %d)", res.StatusCode)
	}
}
