package repocache

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// hold is one holding of a repo's write lease, renewed in the background
// until it is released. A write operation (Write) holds one, and so do the
// storage jobs that change a repo's rows without a cache (compaction).
type hold struct {
	refs  *refstore.Store
	lease refstore.Lease
	ttl   time.Duration
	every time.Duration

	stop     chan struct{}
	stopOnce sync.Once
	renewed  chan struct{}

	// state is the repo's state as the acquire left it, for the write's
	// first sync (refstore.AcquireLeaseState).
	state refstore.State

	hmu sync.Mutex
	// validUntil is when the lease expires as far as this server knows:
	// the TTL counted from before the last acquire or renewal was sent.
	validUntil time.Time
	lost       error
}

// takeLease acquires repo's write lease, waiting while another holder has
// it, and starts renewing it. Release it when done.
func (m *Manager) takeLease(ctx context.Context, repoID string) (*hold, error) {
	l, st, sent, err := m.acquire(ctx, repoID)
	if err != nil {
		return nil, err
	}
	h := &hold{
		refs: m.opts.Refs, lease: l, state: st, ttl: m.opts.LeaseTTL, every: m.opts.RenewEvery,
		stop: make(chan struct{}), renewed: make(chan struct{}),
		validUntil: sent.Add(m.opts.LeaseTTL),
	}
	go h.renew()
	return h, nil
}

// acquire takes the lease, retrying with backoff while it is held. sent
// is when the request that took it was sent: the lease's TTL counts from
// no earlier, so a write that waited longer than the TTL for another
// holder is not born expired.
func (m *Manager) acquire(ctx context.Context, repoID string) (l refstore.Lease, st refstore.State, sent time.Time, err error) {
	wait := 5 * time.Millisecond
	for {
		m.leaseTries.Add(1)
		sent = time.Now()
		l, st, err = m.opts.Refs.AcquireLeaseState(ctx, repoID, m.opts.Holder, m.opts.LeaseTTL)
		if !errors.Is(err, refstore.ErrLeaseHeld) {
			return l, st, sent, err
		}
		// Jitter keeps waiters from retrying in step.
		d := wait/2 + time.Duration(rand.Int64N(int64(wait)))
		select {
		case <-ctx.Done():
			return refstore.Lease{}, refstore.State{}, time.Time{}, fmt.Errorf("repocache: waiting for the write lease on %s: %w", repoID, ctx.Err())
		case <-time.After(d):
		}
		wait = min(wait*2, 250*time.Millisecond)
	}
}

// renew extends the lease every period. A renewal refused as lost, or
// failing for longer than the TTL, marks the lease lost. It never cancels
// anything: the commit step must not be killed mid-transaction.
func (h *hold) renew() {
	defer close(h.renewed)
	t := time.NewTimer(h.every)
	defer t.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-t.C:
		}
		sent := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), h.every)
		err := h.refs.RenewLease(ctx, h.lease, h.ttl)
		cancel()
		switch {
		case err == nil:
			h.hmu.Lock()
			h.validUntil = sent.Add(h.ttl)
			h.hmu.Unlock()
			t.Reset(h.every)
		case errors.Is(err, refstore.ErrLeaseLost):
			h.markLost(fmt.Errorf("a renewal was refused: %w", err))
			return
		case h.Err() != nil:
			// Renewals failed until the lease ran out; Err says so.
			return
		default:
			t.Reset(h.every / 4)
		}
	}
}

func (h *hold) stopRenewing() {
	h.stopOnce.Do(func() { close(h.stop) })
	<-h.renewed
}

// markLost records why the lease is lost, the first time. err matches
// refstore.ErrLeaseLost: the fencing check's refusal as Commit returned
// it, a refused renewal, or the commit step finding another writer's
// objects.
func (h *hold) markLost(err error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.lost == nil {
		h.lost = err
	}
}

// Err is non-nil once the lease is lost, because a renewal was refused or
// because its expiry passed without one.
func (h *hold) Err() error {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.lost == nil && time.Now().After(h.validUntil) {
		h.lost = fmt.Errorf("%w: expired at %s by this server's clock, without a renewal", refstore.ErrLeaseLost, h.validUntil.Format(time.RFC3339Nano))
	}
	return h.lost
}

// Lease is the holding itself.
func (h *hold) Lease() refstore.Lease { return h.lease }

// release stops the renewals and frees the lease. A lease already lost is
// not an error: the fencing check refused whatever came after the loss.
func (h *hold) release(ctx context.Context) error {
	err := h.releaseLease(ctx)
	if errors.Is(err, refstore.ErrLeaseLost) {
		return nil
	}
	return err
}

// releaseLease is release, with refstore.ErrLeaseLost when the lease was
// no longer this holding's.
func (h *hold) releaseLease(ctx context.Context) error {
	h.stopRenewing()
	return h.refs.ReleaseLease(context.WithoutCancel(ctx), h.lease)
}
