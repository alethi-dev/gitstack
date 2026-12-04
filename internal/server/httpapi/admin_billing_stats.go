package httpapi

import (
	"context"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/billing"
)

// AdminBillingFacts summarizes Stripe-managed billing state for the admin
// console: how many distinct namespaces are paying (a namespace with several
// subscription rows, say a canceled one and its replacement, counts once) and
// which are in a payment-failure grace window (with the deadline), soonest
// deadline first, so the health banner names the namespace most at risk of
// dropping to free. Every
// namespace with a managed_by=stripe non-free plan has, by construction, a
// billing_subscriptions row (the Applier is the only writer of that
// managed_by value, and it always accompanies a subscription event), so
// iterating ListSubscriptions is sufficient without a dedicated
// account_plans aggregate query.
//
// Returns (nil, nil) when billing isn't wired (billingStore or plans is nil).
// The ui/server wiring leaves the provider itself nil when the Stripe client
// is disabled (see nodes/httpapi/httpserver.go), so the overview hides
// billing entirely; the guard keeps the method safe to call directly too.
// A failed subscription read is logged and returned.
func (s *Server) AdminBillingFacts(ctx context.Context) (*adminhealth.Billing, error) {
	if s.billingStore == nil || s.plans == nil {
		return nil, nil
	}
	subs, err := s.billingStore.ListSubscriptions(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin billing stats: list subscriptions", "err", err)
		return nil, err
	}

	// Every plan in one read, rather than one per subscription.
	stored, err := s.plans.All(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin billing stats: list plans", "err", err)
		return nil, err
	}

	paying, pastDue := billingPosture(subs, stored, time.Now())
	return &adminhealth.Billing{Paying: len(paying), PastDue: pastDue}, nil
}

// billingPosture is the rule AdminBillingFacts and AdminBillingList share:
// the paying namespaces (a Stripe-managed plan on a paid tier), sorted,
// each once however many subscription rows it has, and the past-due ones
// with their grace end, soonest first. A namespace with two subscriptions
// in grace is past due once, at the sooner end.
func billingPosture(subs []billing.Subscription, stored map[string]plans.Plan, now time.Time) ([]string, []adminhealth.PastDue) {
	paying := map[string]bool{}
	graceEnds := map[string]time.Time{}
	for _, sub := range subs {
		// A namespace with no plan row is free and manual, as Info has it.
		tier, managedBy := plans.TierFree, plans.ManagedManual
		if p, ok := stored[sub.Namespace]; ok {
			tier, managedBy = p.Tier, p.ManagedBy
		}
		if managedBy == plans.ManagedStripe && tier != plans.TierFree {
			paying[sub.Namespace] = true
		}
		// Only a RUNNING window: an expired grace marker stays on the row
		// after the sweeper handles it (billing.grantsPro), and that
		// namespace is no longer at risk, it has already been dealt with.
		// A terminal (canceled) row is not at risk either, whatever grace
		// marker it kept.
		if managedBy == plans.ManagedStripe && !billing.IsTerminalStatus(sub.Status) && now.Before(sub.GraceUntil) {
			if g, ok := graceEnds[sub.Namespace]; !ok || sub.GraceUntil.Before(g) {
				graceEnds[sub.Namespace] = sub.GraceUntil
			}
		}
	}
	names := make([]string, 0, len(paying))
	for ns := range paying {
		names = append(names, ns)
	}
	sort.Strings(names)
	var pastDue []adminhealth.PastDue
	for ns, g := range graceEnds {
		pastDue = append(pastDue, adminhealth.PastDue{Namespace: ns, GraceEnds: g})
	}
	sort.Slice(pastDue, func(i, j int) bool {
		if !pastDue[i].GraceEnds.Equal(pastDue[j].GraceEnds) {
			return pastDue[i].GraceEnds.Before(pastDue[j].GraceEnds)
		}
		return pastDue[i].Namespace < pastDue[j].Namespace
	})
	return names, pastDue
}
