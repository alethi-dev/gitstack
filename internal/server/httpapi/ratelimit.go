package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// Per-IP rate limiting for the public authentication surfaces (#135, #201):
// POST /api/v1/auth/cli/begin, POST /api/v1/auth/cli/claim,
// GET /auth/github/start, and GET /auth/github/callback are all reachable
// without credentials, so they need an application-level request-rate
// bound in addition to the pending-store caps. Token buckets, keyed by client IP (clientIP:
// the first address that isn't one of our proxies), and by its /64 for
// IPv6 (clientip.Key), since one IPv6 client can send from any address in
// its /64. Limits are constants, like the pending-store caps: they bound
// abuse, not legitimate use.
const (
	// Begin/OAuth-start tier: a human signs in a handful of times a day;
	// burst 10 covers a shared office NAT starting several logins at
	// once, refilling one attempt every 6 seconds.
	authBeginBurst     = 10
	authBeginPerSecond = 1.0 / 6.0
	// Claim tier: `gs login` polls claim every 2 seconds (0.5/s) for up
	// to the 10-minute handshake TTL. 2/s with burst 60 tolerates
	// several concurrent logins behind one NAT while still bounding a
	// brute-force at ~7200 guesses/hour/IP.
	authClaimBurst     = 60
	authClaimPerSecond = 2.0

	// rateLimitMaxKeys bounds the limiter's own per-IP state — it is
	// itself a public pending-state store. At the cap, the stalest
	// bucket is evicted (resetting one IP's budget), which is benign
	// compared to unbounded growth.
	rateLimitMaxKeys = 10000
	// rateLimitIdleTTL is how long an untouched bucket stays before the
	// store may reclaim it, and only once it has also refilled to its
	// burst (bucketExpiry), so dropping it loses nothing.
	rateLimitIdleTTL = 10 * time.Minute
)

// rlBucket is one key's token bucket. Tokens refill lazily on Allow. The
// fields are exported so a shared store can encode the bucket.
type rlBucket struct {
	Tokens float64   `json:"t"`
	Last   time.Time `json:"l"`
}

// tokenBuckets is a bounded ttlstore of token buckets whose rate and burst
// are supplied per call, shared by ipRateLimiter and accountRateLimiter. At
// rateLimitMaxKeys the store reclaims expired buckets, then drops the
// least-recently-touched one. All methods are safe for concurrent use.
type tokenBuckets struct {
	now      func() time.Time
	buckets  ttlstore.Store[rlBucket]
	rejected atomic.Uint64
}

func newTokenBuckets(now func() time.Time) *tokenBuckets {
	return &tokenBuckets{
		now:     now,
		buckets: ttlstore.NewMemory(now, ttlstore.Options[rlBucket]{MaxKeys: rateLimitMaxKeys, EvictOldest: true}),
	}
}

// allow reports whether one request under key fits a budget of perSecond
// sustained and burst peak, consuming a token when it does. The store
// evicts rather than refusing, so only a shared store's database can fail
// it; then allowed is false.
func (t *tokenBuckets) allow(ctx context.Context, key string, perSecond, burst float64) (bool, error) {
	now := t.now()
	allowed := false
	err := t.buckets.Update(ctx, key, func(b rlBucket, ok bool) (rlBucket, time.Time, bool) {
		if !ok {
			b = rlBucket{Tokens: burst, Last: now}
		} else {
			b.Tokens += now.Sub(b.Last).Seconds() * perSecond
			// Clamping also handles a downgrade: a bucket carrying a
			// bigger tier's balance shrinks to the new burst on its next
			// request.
			if b.Tokens > burst {
				b.Tokens = burst
			}
			b.Last = now
		}
		allowed = b.Tokens >= 1
		if allowed {
			b.Tokens--
		}
		return b, bucketExpiry(b, now, perSecond, burst), true
	})
	if err != nil {
		return false, err
	}
	if !allowed {
		t.rejected.Add(1)
	}
	return allowed, nil
}

// bucketExpiry is when b may be forgotten: idle for rateLimitIdleTTL and
// refilled to burst. A forgotten key starts over with a full bucket, so
// waiting for the refill keeps a slow-refilling bucket (the hourly signup
// throttle) from handing out a fresh burst after ten idle minutes.
func bucketExpiry(b rlBucket, now time.Time, perSecond, burst float64) time.Time {
	exp := now.Add(rateLimitIdleTTL)
	if perSecond > 0 && b.Tokens < burst {
		if full := now.Add(time.Duration((burst - b.Tokens) / perSecond * float64(time.Second))); full.After(exp) {
			exp = full
		}
	}
	return exp
}

// ipRateLimiter is a bounded set of token buckets at one fixed rate. All
// methods are safe for concurrent use.
type ipRateLimiter struct {
	*tokenBuckets
	perSecond float64
	burst     float64
}

func newIPRateLimiter(now func() time.Time, perSecond float64, burst int) *ipRateLimiter {
	return &ipRateLimiter{
		tokenBuckets: newTokenBuckets(now),
		perSecond:    perSecond,
		burst:        float64(burst),
	}
}

// newSharedIPRateLimiter is newIPRateLimiter with its buckets in the store
// named name on pg, shared by every server: for a limit that should hold
// for the whole deployment, not each server. Each Allow costs a read and a
// write, so it suits a sign-in step, never every request.
func newSharedIPRateLimiter(pg *ttlstore.Postgres, name string, now func() time.Time, perSecond float64, burst int) *ipRateLimiter {
	return &ipRateLimiter{
		tokenBuckets: &tokenBuckets{
			now:     now,
			buckets: ttlstore.NewShared(pg, name, now, ttlstore.Options[rlBucket]{MaxKeys: rateLimitMaxKeys, EvictOldest: true}),
		},
		perSecond: perSecond,
		burst:     float64(burst),
	}
}

// Allow reports whether one request under key fits the budget, consuming
// a token when it does. An error means the limiter's store could not
// answer; the caller refuses the request.
func (l *ipRateLimiter) Allow(ctx context.Context, key string) (bool, error) {
	return l.allow(ctx, key, l.perSecond, l.burst)
}

// Rejected reports how many requests this limiter has refused. Summed
// into the auth_rate_limited_total admin metric.
func (l *ipRateLimiter) Rejected() uint64 {
	return l.rejected.Load()
}

// retryAfterSeconds is how long a 429 tells the client to wait: one
// token's worth of refill, rounded up to at least a second.
func (l *ipRateLimiter) retryAfterSeconds() int {
	secs := int(1 / l.perSecond)
	if secs < 1 {
		secs = 1
	}
	return secs
}

// rateLimitByIP gates a public handler with l, keyed by client IP (an
// IPv6 client by its /64; clientip.RateKey, which on Railway, behind a
// proxy the server does not trust, keys by the address Railway's edge
// reports). Over budget ⇒ 429 rate_limited + Retry-After.
func (s *Server) rateLimitByIP(l *ipRateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok, err := l.Allow(r.Context(), clientip.RateKey(r))
		if err != nil {
			rateLimitUnavailable(w, err)
			return
		}
		if !ok {
			w.Header().Set("Retry-After", strconv.Itoa(l.retryAfterSeconds()))
			writeErr(w, http.StatusTooManyRequests, "rate_limited",
				"too many requests; retry shortly")
			return
		}
		next(w, r)
	}
}

// rateLimitUnavailable answers a request whose limiter could not be read:
// a retryable 503, never a pass, since the limit may guard a guess.
func rateLimitUnavailable(w http.ResponseWriter, err error) {
	log.Warn("rate limiter unavailable", "err", err)
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusServiceUnavailable, "rate_limit_unavailable", "try again in a few seconds")
}
