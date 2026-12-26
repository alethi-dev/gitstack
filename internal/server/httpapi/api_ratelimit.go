package httpapi

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// Per-account rate limiting for the JSON API.
// Token buckets keyed by the ACCOUNT's ULID, with the rate coming from the
// account's plan tier (plans.Entitlements.APIRequestsPerMinute: Free 60/min,
// Pro 300/min, Enterprise Unlimited; burst = the per-minute number).
//
// SCOPE, all deliberate and pinned by tests:
//
//   - Applies AFTER auth, and ONLY to requests authenticated by a TOKEN
//     credential (Bearer / Basic -- the gs CLI and agent tokens). The auth
//     middleware records the scheme in ctxKeyAuthVia, which is the single
//     seam this check reads.
//   - Cookie-session browser traffic is EXEMPT: the web UI's diff viewer
//     fans out one request per changed file, and a browsing user must not
//     drain their own CLI budget.
//   - Anonymous traffic is exempt here; the public auth endpoints keep
//     their per-IP limiters (ratelimit.go), which bound the unauthenticated
//     surface.
//   - The git smart-HTTP transport lives on its own route tree and never
//     passes through this middleware; git has its own concurrency governor.
//     The SSE stream (GET /api/v1/repos/{ns}/{name}/events) IS under this
//     middleware: a token-credentialed client spends one token per stream
//     open, while the browser stream rides the cookie exemption. Charging
//     the connect is deliberate -- it bounds reconnect storms and keeps the
//     events route from becoming a free unmetered path for token callers.
//   - Obeys GITSTACK_PLAN_ENFORCE (ships false) and the site-admin bypass,
//     like every other plan gate (see syncQuotaExceeded).
//
// The tier is resolved per request via apiEntitlements: the most generous
// rate among the account's plan identities -- its personal namespace and
// every org it is a member of -- so a free account in a paying Pro org (or a
// comped Enterprise org) gets the org's rate. The limit stays per-account
// (all of an account's tokens share one pool, keyed by ULID) rather than
// per-namespace-touched, and reuses the gate seam's fail-closed posture: an
// unreadable tier degrades that namespace to free's rate rather than to no
// limit. apiEntitlements memoizes each namespace's resolve for a short TTL
// (see tier_cache.go) so an enforced deploy does not pay
// resolver.Effective's database reads on every token request; failed reads are
// never cached, so the degraded budget lasts one request, not one TTL.

// accountRateLimiter is a bounded set of token buckets whose rate and burst
// are supplied per call, because different accounts run at different tiers
// (and an account's tier can change between requests -- the bucket adopts
// the new budget on its next request). Same key hygiene as ipRateLimiter
// (tokenBuckets). All methods are safe for concurrent use.
type accountRateLimiter struct {
	*tokenBuckets
}

func newAccountRateLimiter(now func() time.Time) *accountRateLimiter {
	return &accountRateLimiter{tokenBuckets: newTokenBuckets(now)}
}

// Allow reports whether one request under key fits a budget of perSecond
// sustained and burst peak, consuming a token when it does.
//
// Its buckets stay in this process's memory, on each server: it runs on
// every API request, where a shared store would cost a database round
// trip each. With two servers an account's budget is, at most, doubled.
// The in-memory store never fails, so the error is not checked.
func (l *accountRateLimiter) Allow(key string, perSecond, burst float64) bool {
	ok, _ := l.allow(context.Background(), key, perSecond, burst)
	return ok
}

// Rejected reports how many requests this limiter has refused. Surfaced as
// the api_rate_limited_total health metric, next to auth_rate_limited_total.
func (l *accountRateLimiter) Rejected() uint64 {
	return l.rejected.Load()
}

// retryAfterForRate is how long a 429 tells the client to wait: one token's
// worth of refill at perSecond, rounded up to at least a second. The
// per-rate sibling of ipRateLimiter.retryAfterSeconds.
func retryAfterForRate(perSecond float64) int {
	if perSecond <= 0 {
		return 1
	}
	secs := int(math.Ceil(1 / perSecond))
	if secs < 1 {
		secs = 1
	}
	return secs
}

// apiRateBudget resolves the caller's rate budget: the per-minute allowance
// and the bucket key, or limited=false when this request is not subject to
// the per-account limit at all (enforcement off, non-token credential, site
// admin, or an unlimited tier).
func (s *Server) apiRateBudget(r *http.Request) (perMinute int, key string, limited bool) {
	if !s.planEnforced() {
		return 0, "", false
	}
	via, _ := r.Context().Value(ctxKeyAuthVia).(string)
	if via != "bearer" && via != "basic" {
		// Cookie sessions and anonymous callers are exempt by design; see
		// the file comment.
		return 0, "", false
	}
	u := ctxUser(r)
	if u == nil || u.ULID == "" {
		// A token-authed request always carries a user; guard anyway so a
		// future auth change cannot pool every keyless request together.
		return 0, "", false
	}
	if s.isSiteAdmin(r) {
		// Site admins are staff: the universal plan-gate bypass. Not for
		// an admin's scoped token (isSiteAdmin).
		return 0, "", false
	}
	ent := s.apiEntitlements(r.Context(), u)
	if ent.APIRequestsPerMinute == plans.Unlimited || ent.APIRequestsPerMinute <= 0 {
		// Unlimited tier; <= 0 additionally guards a zero-valued
		// Entitlements from some future resolver path -- an absent rate
		// must fail open, never as "0 requests allowed".
		return 0, "", false
	}
	return ent.APIRequestsPerMinute, u.ULID, true
}

// apiRateLimit gates the JSON API route tree with the per-account limiter.
// Over budget: 429 rate_limited + Retry-After, the same envelope the per-IP
// auth limiters emit, so clients handle both with one code path.
func (s *Server) apiRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		perMinute, key, limited := s.apiRateBudget(r)
		if !limited {
			next.ServeHTTP(w, r)
			return
		}
		perSecond := float64(perMinute) / 60
		if !s.apiLimiter.Allow(key, perSecond, float64(perMinute)) {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterForRate(perSecond)))
			writeErr(w, http.StatusTooManyRequests, "rate_limited",
				"API rate limit exceeded for this account; retry shortly")
			return
		}
		next.ServeHTTP(w, r)
	})
}
