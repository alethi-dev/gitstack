package billing

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// Drift is one field that disagrees between a locally stored subscription
// and Stripe's live view of it.
type Drift struct {
	Namespace    string
	Subscription string // Stripe subscription id
	Field        string // "status" | "quantity" | "price_id" | "current_period_end" | "stripe_customer_id"
	Local        string
	Stripe       string
}

// ManualConflict flags a namespace whose plan is manually managed
// (managed_by=manual, an admin comp or fraud-freeze) while Stripe reports a
// live paying subscription for it. Never auto-corrected -- reconcile only
// reports it, so a human decides whether the comp or the Stripe
// subscription is the mistake.
type ManualConflict struct {
	Namespace string
	Note      string
}

// ReconcileReport is the result of one reconcile run: how many local
// billing_subscriptions rows were checked against Stripe (terminal rows a
// WithSkipTerminal run passes over are not counted), what disagreed,
// which namespaces need a human look, and (with fix=true) how many rows were
// corrected.
type ReconcileReport struct {
	Checked         int
	Drift           []Drift
	ManualConflicts []ManualConflict
	Fixed           int
}

// Reconciler diffs every locally stored subscription against Stripe's live
// view and, with fix=true, corrects local state and re-asserts the plan
// through the exact same writePlan logic the webhook uses -- it never
// duplicates the managed_by rules, and it never writes to Stripe.
type Reconciler struct {
	store   *Store
	plans   PlanWriter
	applier *Applier
	fetch   SubscriptionFetcher

	// skipTerminal leaves rows in a terminal status (IsTerminalStatus) out
	// of the run entirely: no Stripe fetch, no write. See WithSkipTerminal.
	skipTerminal bool
}

// NewReconciler constructs a Reconciler. applier may be nil (the fix path
// then corrects the local subscription mirror but skips the plan
// reassertion, logging a warning) -- production wiring always sets it
// alongside store/plans/fetch.
func NewReconciler(store *Store, pw PlanWriter, applier *Applier, fetch SubscriptionFetcher) *Reconciler {
	return &Reconciler{store: store, plans: pw, applier: applier, fetch: fetch}
}

// WithSkipTerminal makes Run leave terminal rows (canceled,
// incomplete_expired) alone and returns the Reconciler for chaining. The
// periodic job sets it: Stripe never reactivates a terminal subscription, so
// asking about one every hour only spends Stripe API budget on rows that
// grow without bound as customers come and go. It also keeps an old ended
// subscription from re-asserting free over a namespace that has since
// subscribed again. The admin-triggered run leaves it off and checks every
// row.
func (rc *Reconciler) WithSkipTerminal() *Reconciler {
	rc.skipTerminal = true
	return rc
}

// Run checks every local billing_subscriptions row against Stripe. With
// fix=false (the default) it is purely read-only: no local writes, no plan
// writes, no Stripe writes ever. With fix=true, a row that disagrees with
// Stripe gets its local mirror corrected and (unless the namespace is
// manually managed) its plan re-asserted via Applier.writePlan -- the same
// path the webhook uses, so the managed_by guard is never duplicated.
func (rc *Reconciler) Run(ctx context.Context, fix bool) (ReconcileReport, error) {
	var report ReconcileReport
	subs, err := rc.store.ListSubscriptions(ctx)
	if err != nil {
		return report, err
	}
	for _, local := range subs {
		if rc.skipTerminal && IsTerminalStatus(local.Status) {
			continue
		}
		report.Checked++
		live, err := rc.fetch(ctx, local.ID)
		if err != nil {
			log.ErrorContext(ctx, "billing reconcile: fetch subscription failed",
				"subscription", local.ID, "namespace", local.Namespace, "err", err)
			continue
		}
		rowDrift := diffSubscription(local, live)
		report.Drift = append(report.Drift, rowDrift...)

		manual := rc.namespaceIsManual(ctx, local.Namespace)
		if manual && tierForStatus(string(live.Status)) == plans.TierPro {
			report.ManualConflicts = append(report.ManualConflicts, ManualConflict{
				Namespace: local.Namespace,
				Note:      fmt.Sprintf("managed_by=manual but active stripe subscription %s", local.ID),
			})
		}

		if !fix || len(rowDrift) == 0 {
			continue
		}
		// Same ownership rule as the webhook (customerOwnsNamespace): a row
		// whose subscription is not billed to the namespace's current
		// customer is a leftover of a previous owner of the handle, and must
		// not rewrite the current owner's plan.
		owned, err := customerOwnsNamespace(ctx, rc.store, local.Namespace, subscriptionCustomerID(live))
		if err != nil {
			log.ErrorContext(ctx, "billing reconcile: ownership check failed",
				"subscription", local.ID, "namespace", local.Namespace, "err", err)
			continue
		}
		if !owned {
			log.WarnContext(ctx, "billing reconcile: subscription not billed to the namespace's current customer, skipping fix",
				"subscription", local.ID, "namespace", local.Namespace)
			continue
		}

		row := subscriptionFromStripe(local.Namespace, live)
		row.GraceUntil = local.GraceUntil // grace is server-owned state; Stripe has no equivalent field
		if err := rc.store.UpsertSubscription(ctx, row); err != nil {
			log.ErrorContext(ctx, "billing reconcile: upsert subscription failed",
				"subscription", row.ID, "namespace", row.Namespace, "err", err)
			continue
		}
		report.Fixed++

		if manual {
			// Never plan-rewrite a manual grant; the subscription mirror
			// above is still corrected for observability.
			continue
		}
		if rc.applier == nil {
			log.WarnContext(ctx, "billing reconcile: no applier wired, subscription fixed but plan not re-asserted",
				"namespace", row.Namespace)
			continue
		}
		if err := rc.applier.writePlan(ctx, local.Namespace, "reconcile", "reconcile"); err != nil {
			log.ErrorContext(ctx, "billing reconcile: plan write failed", "namespace", local.Namespace, "err", err)
			continue
		}
	}
	return report, nil
}

// namespaceIsManual reports whether ns's plan account is under an explicit
// manual grant (an admin comp or fraud-freeze), the same guard writePlan
// uses. An unresolvable namespace or a lookup error is treated as "not
// manual" -- logged when it isn't the expected ErrNamespaceNotFound -- since
// the caller (the manual-conflict check) is advisory, not the entitlement
// authority.
func (rc *Reconciler) namespaceIsManual(ctx context.Context, ns string) bool {
	owner, err := rc.plans.ResolveOwner(ctx, ns)
	if err != nil {
		if !errors.Is(err, plans.ErrNamespaceNotFound) {
			log.ErrorContext(ctx, "billing reconcile: resolve owner failed", "namespace", ns, "err", err)
		}
		return false
	}
	_, managedBy, exists, err := rc.plans.Info(ctx, owner.Handle)
	if err != nil {
		log.ErrorContext(ctx, "billing reconcile: plan info failed", "namespace", ns, "err", err)
		return false
	}
	return exists && managedBy == plans.ManagedManual
}

// diffSubscription compares a locally stored subscription row against
// Stripe's live view (converted through the same subscriptionFromStripe
// mapping the webhook applies) and reports every field that disagrees:
// status, quantity, price, and current period end. There is no separate
// "cancel state" field in the schema -- Stripe's cancellation shows up as a
// status transition (e.g. to "canceled"), which the status diff already
// covers.
func diffSubscription(local Subscription, live *stripe.Subscription) []Drift {
	liveRow := subscriptionFromStripe(local.Namespace, live)
	var drift []Drift
	add := func(field, localVal, stripeVal string) {
		if localVal != stripeVal {
			drift = append(drift, Drift{
				Namespace: local.Namespace, Subscription: local.ID,
				Field: field, Local: localVal, Stripe: stripeVal,
			})
		}
	}
	add("status", local.Status, liveRow.Status)
	add("quantity", strconv.Itoa(local.Quantity), strconv.Itoa(liveRow.Quantity))
	add("price_id", local.PriceID, liveRow.PriceID)
	add("current_period_end", formatTime(local.CurrentPeriodEnd), formatTime(liveRow.CurrentPeriodEnd))
	// The customer is compared too, so a row written before it was recorded
	// (migration 00024) reads as drift once and the fix path fills it in.
	add("stripe_customer_id", local.CustomerID, liveRow.CustomerID)
	return drift
}
