package httpapi

import (
	"context"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// seatSyncInterval is how often the seat-count reconciler re-syncs every
// org's Stripe subscription quantity against its current member count. A
// periodic reconciler, not per-mutation hooks, because membership changes
// enter through at least four paths (org settings UI, admin API, org
// creation seeding, GitHub installation sync) and one converging
// loop beats four hooks that can miss. Minutes-scale lag is acceptable (see
// the design doc's "Seat sync" section).
const seatSyncInterval = 10 * time.Minute

// seatSyncStatuses are the subscription statuses eligible for quantity sync.
// A canceled or unpaid subscription is never touched: there is nothing left
// to bill accurately, and unpaid is one step from cancellation.
var seatSyncStatuses = map[string]bool{
	"active":   true,
	"trialing": true,
	"past_due": true,
}

// seatUpdater is the narrow Stripe surface seatSyncOnce needs: updating a
// subscription's seat quantity. Matches billing.Client.UpdateSubscriptionQuantity.
// Threaded through as an explicit parameter (rather than read off s.billing
// inside the loop) so a test can supply a fake and assert on calls without a
// network dependency -- the same shape as billingSweepOnceWith's explicit
// store parameters (billing_sweep.go).
type seatUpdater interface {
	UpdateSubscriptionQuantity(ctx context.Context, subscriptionID string, quantity int64) error
}

// StartSeatSync runs the periodic seat-count reconciler until ctx is done,
// with a leading boot-time run before the first tick: a quantity drift that
// accumulated while the server was down (or a fresh deploy) is corrected
// promptly rather than waiting a full interval. No-op when billing is not
// enabled or the plans/billing stores are not wired. Called once by the
// serve graft node.
func (s *Server) StartSeatSync(ctx context.Context) {
	if !s.billing.Enabled() || s.plans == nil || s.billingStore == nil || s.orgMembers == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:      "billing-seat-sync",
		Scope:     jobs.Cluster,
		Interval:  seatSyncInterval,
		Immediate: true,
		Run:       s.seatSyncOnce,
	})
}

// seatSyncOnce is the production entry point: a thin wrapper over
// seatSyncOnceWithUpdater that always uses the live Stripe client, mirroring
// billingSweepOnce's relationship to billingSweepOnceWith.
func (s *Server) seatSyncOnce(ctx context.Context) {
	s.seatSyncOnceWithUpdater(ctx, s.billing)
}

// seatSyncOnceWithUpdater reconciles every billing subscription's Stripe
// quantity against its namespace's current seat count.
func (s *Server) seatSyncOnceWithUpdater(ctx context.Context, updater seatUpdater) {
	subs, err := s.billingStore.ListSubscriptions(ctx)
	if err != nil {
		log.WarnContext(ctx, "seat sync: list subscriptions", "err", err)
		return
	}
	for _, sub := range subs {
		select {
		case <-ctx.Done():
			return
		default:
		}
		s.seatSyncSubscription(ctx, updater, sub)
	}
}

// seatSyncSubscription reconciles one subscription's Stripe quantity against
// its namespace's current seat count. A seat is a distinct org member; a
// personal namespace is always one seat and is never synced; a namespace
// with a manual plan grant (managed_by=manual, e.g. a comped `max` account)
// is never touched either.
func (s *Server) seatSyncSubscription(ctx context.Context, updater seatUpdater, sub billing.Subscription) {
	if !seatSyncStatuses[sub.Status] {
		return
	}
	owner, err := s.plans.ResolveOwner(ctx, sub.Namespace)
	if err != nil {
		if !errors.Is(err, plans.ErrNamespaceNotFound) {
			log.WarnContext(ctx, "seat sync: resolve owner", "namespace", sub.Namespace, "err", err)
		}
		return
	}
	if owner.Kind != "org" {
		return // personal namespace: always one seat, never synced
	}
	_, managedBy, exists, err := s.plans.Info(ctx, owner.Handle)
	if err != nil {
		log.WarnContext(ctx, "seat sync: plan info", "namespace", owner.Handle, "err", err)
		return
	}
	if exists && managedBy == plans.ManagedManual {
		return
	}
	// CountByOrg surfaces DB errors (#203) instead of collapsing them into 0:
	// treating a transient read failure as a real empty org would floor the
	// seat count to 1 and trigger a spurious Stripe reduction, corrected only
	// on the next tick. Skip this subscription entirely on error and let the
	// next tick retry -- the local row and Stripe both stay untouched.
	count, err := s.orgMembers.CountByOrg(ctx, owner.Handle)
	if err != nil {
		log.WarnContext(ctx, "seat sync: count org members", "namespace", owner.Handle, "err", err)
		return
	}
	want := int64(count)
	if want < 1 {
		want = 1 // floor: an org row should never carry fewer than the owner, but never bill zero
	}
	if want == int64(sub.Quantity) {
		return // already correct: no Stripe call, no audit noise
	}
	if err := updater.UpdateSubscriptionQuantity(ctx, sub.ID, want); err != nil {
		log.WarnContext(ctx, "seat sync: update stripe quantity", "namespace", owner.Handle, "subscription", sub.ID, "err", err)
		return // local row stays as-is; the next tick retries
	}
	if err := s.billingStore.UpdateSubscriptionQuantity(ctx, sub.ID, int(want), time.Now()); err != nil {
		log.ErrorContext(ctx, "seat sync: update local subscription quantity after stripe update", "namespace", owner.Handle, "subscription", sub.ID, "err", err)
		return
	}
	s.RecordAuditAs(ctx, "seat-sync", "billing.seats_synced", "namespace", owner.Handle, map[string]any{
		"from": sub.Quantity, "to": want, "subscription": sub.ID,
	})
}
