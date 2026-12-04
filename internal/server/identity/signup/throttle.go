package signup

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// Throttle is the account-creation velocity cap (#201): one global token
// bucket admitting hourlyCap new accounts per hour with a burst of the same
// size. It is global, not per-IP, so a distributed flood is bounded too; the
// per-IP limits on the sign-in routes are a separate, complementary bound.
// A nil *Throttle is a disabled cap: AllowSignup always admits and Rejected
// reports 0, so callers never nil-check.
type Throttle struct {
	now       func() time.Time
	perSecond float64
	burst     float64

	mu     sync.Mutex
	tokens float64
	last   time.Time

	rejected atomic.Uint64
}

// NewThrottle returns a throttle admitting hourlyCap signups per hour, or
// nil (disabled) when hourlyCap <= 0.
func NewThrottle(now func() time.Time, hourlyCap int) *Throttle {
	if hourlyCap <= 0 {
		return nil
	}
	return &Throttle{
		now:       now,
		perSecond: float64(hourlyCap) / 3600,
		burst:     float64(hourlyCap),
		tokens:    float64(hourlyCap),
		last:      now(),
	}
}

// AllowSignup implements Throttler.
func (t *Throttle) AllowSignup() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.tokens += now.Sub(t.last).Seconds() * t.perSecond
	if t.tokens > t.burst {
		t.tokens = t.burst
	}
	t.last = now
	if t.tokens < 1 {
		t.rejected.Add(1)
		return false
	}
	t.tokens--
	return true
}

// Rejected reports how many signups the cap has refused. Surfaced as the
// signup_throttled_total health metric.
func (t *Throttle) Rejected() uint64 {
	if t == nil {
		return 0
	}
	return t.rejected.Load()
}

// Cap is the total-account capacity gate (#249): once the server holds
// Limit accounts, the gate refuses signups the mode would otherwise admit.
type Cap struct {
	// Limit is GITSTACK_SIGNUP_USER_CAP; 0 disables the cap.
	Limit int
	// Count reports the total number of accounts (a cached count in
	// production). nil, like an error, reads as below the cap.
	Count func(ctx context.Context) (int64, error)
}

// Reached reports whether the cap is reached. False when no cap is set or
// no count is wired. Fails open on a count failure: the cap is a capacity
// knob, not a security boundary, and when the store is truly down the
// signup's own user-store read fails the request anyway.
func (c Cap) Reached(ctx context.Context) bool {
	if c.Limit <= 0 || c.Count == nil {
		return false
	}
	n, err := c.Count(ctx)
	if err != nil {
		log.WarnContext(ctx, "signup user cap: count unavailable; treating as under cap", "err", err)
		return false
	}
	return n >= int64(c.Limit)
}
