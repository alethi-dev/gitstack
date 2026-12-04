package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
)

func TestIPRateLimiterBurstThenRefill(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	l := newIPRateLimiter(func() time.Time { return clk }, 1, 3) // 1/s, burst 3

	for i := 0; i < 3; i++ {
		if !allowIP(l, "ip-a") {
			t.Fatalf("request %d within burst denied", i)
		}
	}
	if allowIP(l, "ip-a") {
		t.Fatal("request over burst allowed")
	}
	if got := l.Rejected(); got != 1 {
		t.Fatalf("Rejected = %d; want 1", got)
	}
	// A different key has its own budget.
	if !allowIP(l, "ip-b") {
		t.Fatal("other key denied")
	}

	// Recovery: one second refills one token.
	clk = clk.Add(time.Second)
	if !allowIP(l, "ip-a") {
		t.Fatal("request after refill denied")
	}
	if allowIP(l, "ip-a") {
		t.Fatal("second request after single refill allowed")
	}
}

func TestIPRateLimiterTokensCapAtBurst(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	l := newIPRateLimiter(func() time.Time { return clk }, 1, 2)
	if !allowIP(l, "ip-a") {
		t.Fatal("first request denied")
	}
	// A long idle period must not bank more than burst.
	clk = clk.Add(time.Hour)
	for i := 0; i < 2; i++ {
		if !allowIP(l, "ip-a") {
			t.Fatalf("request %d within burst denied after idle", i)
		}
	}
	if allowIP(l, "ip-a") {
		t.Fatal("idle period banked more than burst")
	}
}

func TestIPRateLimiterKeyMapIsBounded(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	l := newIPRateLimiter(func() time.Time { return clk }, 1, 1)

	// Distinct keys well past the cap: the map must stay bounded.
	for i := 0; i < rateLimitMaxKeys+500; i++ {
		allowIP(l, fmt.Sprintf("ip-%d", i))
		clk = clk.Add(time.Millisecond)
	}
	n, _ := l.buckets.Len(context.Background())
	if n > rateLimitMaxKeys+1 {
		t.Fatalf("bucket map grew to %d; cap is %d", n, rateLimitMaxKeys)
	}
}

// TestCLIBeginRateLimited429AndOthersUnaffected proves the public begin
// endpoint refuses a single-IP flood with 429 + Retry-After while another
// client IP keeps working.
func TestCLIBeginRateLimited429AndOthersUnaffected(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	srv.WithCLIHandshake(clihandshake.NewStore(time.Now, devices.NewSQLiteStore(dbtest.Open(t))))

	body := func() string {
		return `{"code_challenge":"` + sha256Hex("v") + `","device_name":"flood"}`
	}
	do := func(remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cli/begin", strings.NewReader(body()))
		req.RemoteAddr = remote
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	for i := 0; i < authBeginBurst; i++ {
		if w := do("203.0.113.7:1000"); w.Code != http.StatusOK {
			t.Fatalf("request %d = %d; want 200; body=%s", i, w.Code, w.Body.String())
		}
	}
	w := do("203.0.113.7:1000")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget status = %d; want 429; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "rate_limited") {
		t.Errorf("body = %s; want rate_limited envelope", w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After header")
	}
	// A different client IP is unaffected.
	if w := do("198.51.100.9:2000"); w.Code != http.StatusOK {
		t.Fatalf("other-IP status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
}

// TestOAuthStartRateLimited429: same guarantee for OAuth initiation.
func TestOAuthStartRateLimited429(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	// No OAuth wiring needed: the rate limit sits in front of the
	// handler, and under-budget requests 503 (oauth disabled) rather
	// than 429.
	do := func(remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/auth/github/start", nil)
		req.RemoteAddr = remote
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}
	for i := 0; i < authBeginBurst; i++ {
		if w := do("203.0.113.7:1000"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, w.Code)
		}
	}
	if w := do("203.0.113.7:1000"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget status = %d; want 429", w.Code)
	}
	if w := do("198.51.100.9:2000"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("other-IP status = %d; want 503 (oauth disabled)", w.Code)
	}
}

// oauthStart sends GET /auth/github/start from remote, through a proxy
// that forwarded it for xff when xff is set. OAuth is not wired, so a
// request under budget answers 503 and one over it 429.
func oauthStart(srv *testServer, remote, xff string) int {
	req := httptest.NewRequest(http.MethodGet, "/auth/github/start", nil)
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w.Code
}

// oauthStartRealIP is oauthStart with X-Real-IP set to xRealIP, as
// Railway's edge sets it.
func oauthStartRealIP(srv *testServer, remote, xff, xRealIP string) int {
	req := httptest.NewRequest(http.MethodGet, "/auth/github/start", nil)
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if xRealIP != "" {
		req.Header.Set("X-Real-IP", xRealIP)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w.Code
}

// An IPv6 client can send from any address in its /64, so the auth tier
// keys it by the /64: rotating addresses within it shares one budget,
// and another /64 keeps its own.
func TestAuthRateLimitKeysAnIPv6SlashSixtyFour(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	for i := 0; i < authBeginBurst; i++ {
		if code := oauthStart(srv, fmt.Sprintf("[2001:db8:1:2::%x]:1000", i+1), ""); code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, code)
		}
	}
	if code := oauthStart(srv, "[2001:db8:1:2::ffff]:1000", ""); code != http.StatusTooManyRequests {
		t.Fatalf("another address in the same /64 = %d; want 429", code)
	}
	if code := oauthStart(srv, "[2001:db8:1:3::1]:1000", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("another /64 = %d; want 503 (oauth disabled)", code)
	}
}

// With GITSTACK_TRUSTED_PROXIES set, a client that reaches the server
// directly cannot get a fresh budget by sending a new X-Forwarded-For each
// time, while clients behind a listed proxy keep a budget each.
func TestAuthRateLimitWithTrustedProxies(t *testing.T) {
	proxies, err := clientip.ParseProxies([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(proxies))
	srv := newTestServerWithSeed(t)
	for i := 0; i < authBeginBurst; i++ {
		if code := oauthStart(srv, "203.0.113.7:1000", fmt.Sprintf("198.51.100.%d", i+1)); code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, code)
		}
	}
	if code := oauthStart(srv, "203.0.113.7:1000", "198.51.100.200"); code != http.StatusTooManyRequests {
		t.Fatalf("direct client with a forged X-Forwarded-For = %d; want 429", code)
	}
	if code := oauthStart(srv, "10.0.0.2:1000", "198.51.100.9"); code != http.StatusServiceUnavailable {
		t.Fatalf("a client behind the listed proxy = %d; want 503 (oauth disabled)", code)
	}
	if code := oauthStart(srv, "10.0.0.2:1000", "203.0.113.7"); code != http.StatusTooManyRequests {
		t.Fatalf("the limited client through the listed proxy = %d; want 429", code)
	}
}

// On Railway, with neither GITSTACK_TRUSTED_PROXIES nor the Cloudflare
// origin secret set, every visitor reaches the server from Railway's edge
// address. One visitor spending the auth tier's budget must not lock out
// the others: the limit keys on X-Real-IP, which Railway's edge
// overwrites. X-Forwarded-For is never read for the key. A client that
// reaches the server directly still cannot forge one.
func TestAuthRateLimitBehindAnUntrustedProxy(t *testing.T) {
	t.Cleanup(clientip.Use(clientip.Proxies{}.WithRailway(true)))
	srv := newTestServerWithSeed(t)
	for i := 0; i < authBeginBurst; i++ {
		if code := oauthStartRealIP(srv, "100.64.0.3:1000", "", "203.0.113.7"); code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, code)
		}
	}
	if code := oauthStartRealIP(srv, "100.64.0.3:1000", "", "203.0.113.7"); code != http.StatusTooManyRequests {
		t.Fatalf("the busy visitor = %d; want 429", code)
	}
	if code := oauthStartRealIP(srv, "100.64.0.3:1000", "", "198.51.100.9"); code != http.StatusServiceUnavailable {
		t.Fatalf("another visitor through the same proxy = %d; want 503 (oauth disabled)", code)
	}
	if code := oauthStartRealIP(srv, "100.64.0.3:1000", "198.51.100.9", "203.0.113.7"); code != http.StatusTooManyRequests {
		t.Fatalf("the busy visitor naming another address to its left = %d; want 429", code)
	}
	for i := 0; i < authBeginBurst; i++ {
		oauthStart(srv, "198.51.100.50:1000", fmt.Sprintf("192.0.2.%d", i+1))
	}
	if code := oauthStart(srv, "198.51.100.50:1000", "192.0.2.200"); code != http.StatusTooManyRequests {
		t.Fatalf("a direct client with a forged X-Forwarded-For = %d; want 429", code)
	}
}

// Off Railway, with neither GITSTACK_TRUSTED_PROXIES nor the Cloudflare
// origin secret set, a client on the server's own network (a plain nginx
// proxy_pass, a tailnet, a container gateway) cannot pick its own rate
// limit key with X-Forwarded-For: everyone from that peer shares one
// bucket.
func TestAuthRateLimitPrivatePeerCannotForgeItsKey(t *testing.T) {
	t.Cleanup(clientip.Use(clientip.Proxies{}))
	srv := newTestServerWithSeed(t)
	for i := 0; i < authBeginBurst; i++ {
		if code := oauthStart(srv, "127.0.0.1:1000", fmt.Sprintf("192.0.2.%d", i+1)); code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, code)
		}
	}
	if code := oauthStart(srv, "127.0.0.1:1000", "192.0.2.200"); code != http.StatusTooManyRequests {
		t.Fatalf("a private peer naming a new X-Forwarded-For = %d; want 429", code)
	}
}

// TestOAuthCallbackRateLimited429: the callback is the endpoint that
// actually upserts accounts and mints sessions, so it carries the same
// per-IP bound as start (#201) — on its own bucket, so a callback flood
// neither consumes nor depends on start's budget.
func TestOAuthCallbackRateLimited429(t *testing.T) {
	t.Parallel()
	srv := newTestServerWithSeed(t)
	// No OAuth wiring needed: the rate limit sits in front of the
	// handler, and under-budget requests 503 (oauth disabled) rather
	// than 429.
	do := func(path, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = remote
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}
	for i := 0; i < authBeginBurst; i++ {
		if w := do("/auth/github/callback", "203.0.113.7:1000"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, w.Code)
		}
	}
	w := do("/auth/github/callback", "203.0.113.7:1000")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget status = %d; want 429; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "rate_limited") {
		t.Errorf("body = %s; want rate_limited envelope", w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After header")
	}
	// A different client IP is unaffected.
	if w := do("/auth/github/callback", "198.51.100.9:2000"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("other-IP status = %d; want 503 (oauth disabled)", w.Code)
	}
	// Start's budget is untouched by the callback flood: the buckets are
	// separate so one legitimate sign-in still fits after an attack on
	// the callback alone.
	if w := do("/auth/github/start", "203.0.113.7:1000"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("start status after callback flood = %d; want 503 (oauth disabled)", w.Code)
	}
}

// TestCLIClaimRateLimitAllowsPolling: a full legitimate polling session
// (one claim every 2s for the whole 10-minute handshake TTL) never trips
// the claim limiter.
func TestCLIClaimRateLimitAllowsPolling(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	l := newIPRateLimiter(func() time.Time { return clk }, authClaimPerSecond, authClaimBurst)
	polls := int(clihandshake.TTL/(2*time.Second)) + 1
	for i := 0; i < polls; i++ {
		if !allowIP(l, "ip-poller") {
			t.Fatalf("legitimate poll %d denied", i)
		}
		clk = clk.Add(2 * time.Second)
	}
}

// TestIPRateLimiterKeepsUnrefilledBucketPastIdleTTL pins bucketExpiry: a
// forgotten bucket comes back full, so a slow-refilling bucket (the hourly
// signup throttle's shape) must outlive rateLimitIdleTTL until it refills.
func TestIPRateLimiterKeepsUnrefilledBucketPastIdleTTL(t *testing.T) {
	t.Parallel()
	clk := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	l := newIPRateLimiter(func() time.Time { return clk }, 2.0/3600, 2) // 2/hour
	allowIP(l, "ip-a")
	allowIP(l, "ip-a")
	if allowIP(l, "ip-a") {
		t.Fatal("third request inside the hourly burst allowed")
	}

	clk = clk.Add(rateLimitIdleTTL + time.Minute)
	l.buckets.Sweep(context.Background())
	if allowIP(l, "ip-a") {
		t.Fatal("bucket forgotten after the idle TTL: a fresh burst was handed out before the refill")
	}

	// Once refilled, the bucket is dropped and a new one starts full.
	clk = clk.Add(time.Hour)
	l.buckets.Sweep(context.Background())
	if n, _ := l.buckets.Len(context.Background()); n != 0 {
		t.Fatalf("refilled idle bucket kept (Len = %d); want reclaimed", n)
	}
}

// allowIP is l.Allow for a limiter on an in-memory store, which never
// fails.
func allowIP(l *ipRateLimiter, key string) bool {
	ok, err := l.Allow(context.Background(), key)
	if err != nil {
		panic(err)
	}
	return ok
}
