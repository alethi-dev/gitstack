package httpapi

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// billingReconcileInterval is how often the periodic reconcile compares every
// live local subscription against Stripe and fixes what drifted. Webhooks are
// the primary path; this is the backstop for what they cannot guarantee:
// events Stripe delivers out of order (active vs past_due), and events that
// never arrive at all (Stripe gives up retrying after a few days, and a
// delivery during an outage can be lost). Hourly bounds how long a namespace
// can sit on the wrong tier without spending meaningful Stripe API budget:
// one read per live subscription per hour.
const billingReconcileInterval = time.Hour

// StartBillingReconcile runs the reconciler with fix=true on a timer until
// ctx is done, with a leading run at boot (the seat-sync shape): deploys are
// frequent enough that an interval-only loop could be restarted before it
// ever fired. No-op when billing is not enabled or the plans/billing stores
// are not wired. Called once by the serve graft node.
//
// The fix path is the admin reconcile's (billing.Reconciler.Run), so it
// inherits its guarantees: a manual (staff-managed) plan is never rewritten,
// nothing is ever written to Stripe, and plan changes go through the
// webhook's writePlan (audited as actor "reconcile", and invalidating the
// API-rate cache through the applier's plan-changed sink). Terminal
// subscriptions are skipped (Reconciler.WithSkipTerminal).
func (s *Server) StartBillingReconcile(ctx context.Context) {
	if !s.billing.Enabled() || s.plans == nil || s.billingStore == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:      "billing-reconcile",
		Scope:     jobs.Cluster,
		Interval:  billingReconcileInterval,
		Immediate: true,
		Run:       s.billingReconcileOnce,
	})
}

// billingReconcileOnce is one periodic pass. It reads Stripe through the
// same fetch seam the admin reconcile uses (s.billingSubscriptionFetch when a
// test sets it, the live client otherwise). A failed run is logged and left
// for the next tick; a per-subscription fetch failure never stops the rest
// (Reconciler.Run skips it).
func (s *Server) billingReconcileOnce(ctx context.Context) {
	fetch := s.billingSubscriptionFetch
	if fetch == nil {
		fetch = s.billing.GetSubscription
	}
	report, err := billing.NewReconciler(s.billingStore, s.plans, s.billingApplier, fetch).
		WithSkipTerminal().
		Run(ctx, true)
	if err != nil {
		log.WarnContext(ctx, "billing reconcile: periodic run failed", "err", err)
		return
	}
	if len(report.Drift) > 0 || len(report.ManualConflicts) > 0 {
		log.InfoContext(ctx, "billing reconcile: periodic run corrected drift",
			"checked", report.Checked, "drift", len(report.Drift), "fixed", report.Fixed,
			"manual_conflicts", len(report.ManualConflicts))
	}
}
