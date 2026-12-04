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

// billingSweepInterval is how often the grace-expiry sweeper looks for
// subscriptions whose payment-failure grace window has ended. The grace
// window itself is 14 days, so a ten-minute cadence is prompt without adding
// meaningful load.
const billingSweepInterval = 10 * time.Minute

// StartBillingSweep drops namespaces whose payment-failure grace window has
// expired down to the free tier. No-op when billing or plans are unwired.
// Unlike a fixed-interval-only loop, it also runs once immediately before
// entering the ticker: a server that was down past a namespace's grace
// deadline must not make that namespace wait a further interval for its
// stored tier to catch up with reality. Called once by the serve graft node.
func (s *Server) StartBillingSweep(ctx context.Context) {
	if s.billingStore == nil || s.plans == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:      "billing-grace-sweep",
		Scope:     jobs.Cluster,
		Interval:  billingSweepInterval,
		Immediate: true,
		Run:       s.billingSweepOnce,
	})
}

// sweepPlanReader is the account_plans surface billingSweepRow needs.
// Mirrors billing.PlanWriter (webhook_apply.go): a narrow interface so
// tests can inject a failing ResolveOwner/Info without a real DB
// (R389/01KXTNYX). *plans.Store satisfies this with no changes.
type sweepPlanReader interface {
	ResolveOwner(ctx context.Context, ns string) (plans.Owner, error)
	Info(ctx context.Context, key string) (plans.Tier, string, bool, error)
	SetManaged(ctx context.Context, key string, tier plans.Tier, managedBy string) error
}

// sweepGraceStore is the billing_subscriptions surface billingSweepRow
// needs. *billing.Store satisfies this with no changes.
type sweepGraceStore interface {
	GraceExpired(ctx context.Context, now time.Time) ([]billing.Subscription, error)
	ClearGrace(ctx context.Context, subID string) error
	NamespaceTier(ctx context.Context, ns string, now time.Time) (plans.Tier, error)
}

// billingSweepOnce drops every namespace with an expired grace window to the
// free tier, clears the grace marker, and audits the demotion. One bad row
// logs a warning and does not stop the rest from being swept. Thin wrapper
// around billingSweepOnceWith so production always uses the live stores.
func (s *Server) billingSweepOnce(ctx context.Context) {
	billingSweepOnceWith(ctx, s.billingStore, s.plans, s.RecordAuditAs, s.InvalidatePlanEntitlements, s.graceReadOnlyNotice)
	s.graceNoticesOnce(ctx)
}

// billingSweepOnceWith is billingSweepOnce's core, taking its store
// dependencies as explicit parameters so a test can substitute fakes
// (R389/01KXTNYX) -- same split as seatSyncOnce/seatSyncOnceWithUpdater
// (billing_seats.go). planChanged is the API-rate entitlements cache
// invalidation sink (Server.InvalidatePlanEntitlements in production, #244);
// nil is safe (no-op). readOnly is the read-only warning
// (Server.graceReadOnlyNotice), called for each namespace the grace expiry
// leaves on Free; nil sends none.
func billingSweepOnceWith(ctx context.Context, bs sweepGraceStore, pr sweepPlanReader, audit billing.AuditFunc, planChanged func(string), readOnly func(context.Context, billing.Subscription, plans.Owner)) {
	subs, err := bs.GraceExpired(ctx, time.Now().UTC())
	if err != nil {
		log.WarnContext(ctx, "billing sweep: list grace-expired subscriptions", "err", err)
		return
	}
	for _, sub := range subs {
		select {
		case <-ctx.Done():
			return
		default:
		}
		billingSweepRow(ctx, bs, pr, audit, planChanged, readOnly, sub)
	}
}

// billingSweepRow handles one expired-grace subscription. The demotion is
// not decided from this subscription alone: the tier is recomputed across
// all of the namespace's subscriptions (billing.Store.NamespaceTier), in
// which an expired grace window already takes this one out of the
// pro-granting set. So a namespace whose expired subscription has a live
// sibling on the current customer (a second subscription created in the
// Stripe dashboard, say) stays pro, and one whose expired subscription was
// its only live one goes free, as before.
//
// The expired grace marker is LEFT on the row (except for the manual and
// vanished-namespace cases below): it is what keeps the unpaid subscription
// out of the pro-granting set when a later event recomputes the tier (a
// past_due -> unpaid update, say), until invoice.paid clears it. The row
// therefore keeps surfacing here on later sweeps, which find the stored
// tier already matching and do nothing: no write, no audit.
func billingSweepRow(ctx context.Context, bs sweepGraceStore, pr sweepPlanReader, audit billing.AuditFunc, planChanged func(string), readOnly func(context.Context, billing.Subscription, plans.Owner), sub billing.Subscription) {
	owner, err := pr.ResolveOwner(ctx, sub.Namespace)
	if errors.Is(err, plans.ErrNamespaceNotFound) {
		// The namespace is gone; nothing left to demote. Clear the grace
		// marker so this row stops surfacing on every future sweep.
		if cErr := bs.ClearGrace(ctx, sub.ID); cErr != nil {
			log.WarnContext(ctx, "billing sweep: clear grace for vanished namespace",
				"subscription", sub.ID, "namespace", sub.Namespace, "err", cErr)
		}
		return
	}
	if err != nil {
		log.WarnContext(ctx, "billing sweep: resolve owner", "subscription", sub.ID, "namespace", sub.Namespace, "err", err)
		return
	}

	tier, managedBy, exists, err := pr.Info(ctx, owner.Handle)
	if err != nil {
		log.WarnContext(ctx, "billing sweep: plan info", "subscription", sub.ID, "namespace", owner.Handle, "err", err)
		return
	}
	if exists && managedBy == plans.ManagedManual {
		// Admin comp outranks Stripe state: leave the tier alone, but the
		// grace marker is Stripe's own bookkeeping and must still clear so
		// the grace banner stops.
		if cErr := bs.ClearGrace(ctx, sub.ID); cErr != nil {
			log.WarnContext(ctx, "billing sweep: clear grace for manually-managed namespace",
				"subscription", sub.ID, "namespace", owner.Handle, "err", cErr)
		} else if planChanged != nil {
			// Clearing an EXPIRED grace row changes the effective answer:
			// the resolver's defensive branch stops overriding the comped
			// tier with free, so any cached free-shaped budget must drop.
			planChanged(owner.Handle)
		}
		return
	}
	want, err := bs.NamespaceTier(ctx, sub.Namespace, time.Now())
	if err != nil {
		log.WarnContext(ctx, "billing sweep: namespace tier", "subscription", sub.ID, "namespace", owner.Handle, "err", err)
		return
	}
	if want == plans.TierFree && tier == plans.TierFree && readOnly != nil {
		// Free already (an earlier sweep demoted it, maybe on a server
		// that died before its warning was queued): the warning is keyed
		// to this grace period, so asking again sends it at most once.
		readOnly(ctx, sub, owner)
	}
	if want != plans.TierFree || tier == plans.TierFree {
		// Either a live sibling still grants pro (the sweep never demotes
		// on one subscription's say-so, and promotions are the webhook's
		// and reconcile's job), or the namespace is already free: a prior
		// sweep or webhook got here first. Deliberately no audit on the
		// already-free path: this state is bit-for-bit indistinguishable
		// from an account that reached free through an unrelated path
		// (e.g. a Stripe cancellation webhook) and never had a real
		// demotion tied to this grace window (R389/01KXTNYH). The one place
		// we know for certain a real demotion just happened is right after
		// SetManaged succeeds, below -- that's where the audit fires.
		return
	}

	if err := pr.SetManaged(ctx, owner.Handle, plans.TierFree, plans.ManagedStripe); err != nil {
		log.WarnContext(ctx, "billing sweep: set plan free", "subscription", sub.ID, "namespace", owner.Handle, "err", err)
		return
	}
	// A real stored-tier demotion: invalidate the API-rate entitlements cache
	// right after the write, same placement as writePlan's fire (#244).
	if planChanged != nil {
		planChanged(owner.Handle)
	}
	// Audit right after the tier write succeeds: later sweeps over the same
	// row see the tier already free and take the "already free" branch
	// above, which does not re-audit (R389/01KXTNYH) -- so recording it
	// here, tied to the write that actually happened, is the only point
	// where we know for certain this is a real, new demotion rather than a
	// previously-audited or never-happened one.
	audit(ctx, "stripe-sweeper", "plan.grace_expired", "namespace", owner.Handle, map[string]any{
		"subscription": sub.ID,
		"grace_until":  sub.GraceUntil.UTC().Format(time.RFC3339),
	})
	log.InfoContext(ctx, "billing sweep: demoted namespace to free after grace expiry",
		"namespace", owner.Handle, "subscription", sub.ID)
	if readOnly != nil {
		readOnly(ctx, sub, owner)
	}
}
