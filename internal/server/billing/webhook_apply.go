package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// gracePeriod is the payment-failure grace window (design doc: "Payment
// failure gets a 14-day grace period").
const gracePeriod = 14 * 24 * time.Hour

// PlanWriter is the account_plans surface the Applier needs. Implemented by
// *plans.Store; a narrow interface here keeps this package's tests from
// needing a real DB for plan-write assertions.
type PlanWriter interface {
	SetManaged(ctx context.Context, key string, tier plans.Tier, managedBy string) error
	Info(ctx context.Context, key string) (plans.Tier, string, bool, error)
	ResolveOwner(ctx context.Context, ns string) (plans.Owner, error)
}

// AuditFunc records an admin_audit row. Matches httpapi.Server.RecordAuditAs;
// the httpapi wiring passes that method in directly. nil is safe (no-op) so
// tests can skip it.
type AuditFunc func(ctx context.Context, actorULID, action, targetType, targetID string, args map[string]any)

// SubscriptionFetcher fetches a subscription by ID from Stripe. Matches
// billing.Client.GetSubscription; injected as a func value (rather than a
// *Client) so tests can supply a canned subscription without a network call.
type SubscriptionFetcher func(ctx context.Context, id string) (*stripe.Subscription, error)

// CaptureFunc records a product analytics event. Matches
// analytics.Client.Capture; injected as a func value so this package stays
// free of an analytics dependency (same pattern as AuditFunc). nil is safe
// (no-op).
type CaptureFunc func(distinctID, event string, props map[string]any)

// PlanChangedFunc is notified with the plan OWNER handle whenever an applier
// action may have changed the handle's EFFECTIVE entitlements, so caches
// keyed on that handle can drop their entry (httpapi's API-rate entitlements
// cache, #244). That includes skipped stored-tier writes: a ClearGrace on
// invoice.paid changes the effective answer without touching the row, and
// writePlan then takes a skip branch. The sink is an idempotent cache
// delete, so spurious fires are free. Matches
// httpapi.Server.InvalidatePlanEntitlements; injected as a func value so
// this package stays free of an httpapi dependency (same pattern as
// AuditFunc/CaptureFunc). nil is safe (no-op).
type PlanChangedFunc func(handle string)

// Applier applies verified Stripe webhook events to local state:
// billing_customers, billing_subscriptions, and (through PlanWriter)
// account_plans. The caller (httpapi's stripe webhook handler) owns
// signature verification and billing_events idempotency; by the time an
// event reaches Apply it is trusted and not a replay.
type Applier struct {
	store             *Store
	plans             PlanWriter
	audit             AuditFunc
	fetchSubscription SubscriptionFetcher
	capture           CaptureFunc
	planChanged       PlanChangedFunc
}

// NewApplier constructs an Applier. audit and fetchSubscription may be nil
// (audit becomes a no-op; fetchSubscription's absence only matters for
// checkout.session.completed, which errors if it's needed and missing).
func NewApplier(store *Store, pw PlanWriter, audit AuditFunc, fetchSubscription SubscriptionFetcher) *Applier {
	return &Applier{store: store, plans: pw, audit: audit, fetchSubscription: fetchSubscription}
}

// WithCapture attaches a product-analytics sink and returns the Applier for
// chaining. Kept off NewApplier's signature so the existing callers and tests
// stay unchanged; nil (or never calling this) leaves analytics a no-op.
func (a *Applier) WithCapture(c CaptureFunc) *Applier {
	a.capture = c
	return a
}

// WithPlanChanged attaches a plan-write notification sink and returns the
// Applier for chaining, mirroring WithCapture. Covers every writePlan
// caller through this Applier: all the webhook events that write plans AND
// Reconciler.Run's fix path, which reuses the same instance.
func (a *Applier) WithPlanChanged(f PlanChangedFunc) *Applier {
	a.planChanged = f
	return a
}

// Apply processes one verified Stripe event. Unhandled event types are a
// no-op success (the caller marks the event processed and responds 200) --
// Stripe's account can emit many event types we don't act on.
func (a *Applier) Apply(ctx context.Context, event stripe.Event) error {
	switch event.Type {
	case stripe.EventTypeCheckoutSessionCompleted:
		return a.applyCheckoutCompleted(ctx, event)
	case stripe.EventTypeCustomerSubscriptionCreated, stripe.EventTypeCustomerSubscriptionUpdated:
		return a.applySubscriptionUpsert(ctx, event)
	case stripe.EventTypeCustomerSubscriptionDeleted:
		return a.applySubscriptionDeleted(ctx, event)
	case stripe.EventTypeInvoicePaymentFailed:
		return a.applyPaymentFailed(ctx, event)
	case stripe.EventTypeInvoicePaid:
		return a.applyInvoicePaid(ctx, event)
	default:
		return nil
	}
}

// applyCheckoutCompleted links the namespace to its Stripe customer and (for
// our one subscription-mode SKU) its subscription, then re-asserts the plan.
//
// The checkout session's embedded subscription reference is unexpanded (an
// ID only) unless the Checkout Session was created with expand=[subscription]
// -- issue #181 (checkout flow) may or may not do that, so this fetches the
// subscription fresh via the Stripe API rather than assuming expansion,
// per the issue spec ("fetch the subscription (session.Subscription)").
// customer.subscription.created typically arrives around the same time and
// would otherwise populate the same row; fetching here means the plan flips
// to pro off this event alone even if that sibling event is delayed or lost.
func (a *Applier) applyCheckoutCompleted(ctx context.Context, event stripe.Event) error {
	var session stripe.CheckoutSession
	if err := json.Unmarshal(event.Data.Raw, &session); err != nil {
		return fmt.Errorf("decode checkout session: %w", err)
	}
	ns := session.ClientReferenceID
	if ns == "" {
		log.WarnContext(ctx, "billing: checkout.session.completed with no client_reference_id, dropping",
			"event", event.ID, "session", session.ID)
		return nil
	}
	if session.Customer == nil || session.Customer.ID == "" {
		return fmt.Errorf("checkout session %s missing customer", session.ID)
	}
	// Ownership: StartCheckout pre-creates the customer and records it
	// before handing out the session, so a namespace's own checkout always
	// completes with its recorded customer (or, when that local write
	// failed, with no row at all, which the upsert below then fills in). A
	// DIFFERENT recorded customer means the session belongs to someone else:
	// typically a deleted account's checkout paid after its handle was
	// claimed again. Adopting it would hand the new owner the old owner's
	// customer, so it is dropped as handled.
	existing, err := a.store.CustomerByNamespace(ctx, ns)
	if err != nil {
		return fmt.Errorf("load customer for %s: %w", ns, err)
	}
	if existing != nil && existing.StripeCustomerID != session.Customer.ID {
		log.WarnContext(ctx, "billing: checkout.session.completed for a customer the namespace does not own, dropping",
			"event", event.ID, "session", session.ID, "namespace", ns, "customer", session.Customer.ID)
		return nil
	}
	if err := a.store.UpsertCustomer(ctx, Customer{Namespace: ns, StripeCustomerID: session.Customer.ID}); err != nil {
		return fmt.Errorf("upsert customer: %w", err)
	}
	// The session is paid, so it is no longer the namespace's open one:
	// forget it, unless a newer checkout has already replaced it (that one
	// is still open and a later checkout must still be able to expire it).
	if err := a.store.ClearCheckoutSession(ctx, ns, session.ID); err != nil {
		return fmt.Errorf("clear checkout session: %w", err)
	}
	if session.Subscription == nil || session.Subscription.ID == "" {
		// Not a subscription-mode checkout. Shouldn't happen for our one SKU,
		// but the customer link above is still valid and worth keeping.
		return nil
	}
	if a.fetchSubscription == nil {
		return fmt.Errorf("billing: no subscription fetcher configured, cannot resolve subscription %s", session.Subscription.ID)
	}
	sub, err := a.fetchSubscription(ctx, session.Subscription.ID)
	if err != nil {
		return fmt.Errorf("fetch subscription %s: %w", session.Subscription.ID, err)
	}
	row := subscriptionFromStripe(ns, sub)
	if err := a.store.UpsertSubscription(ctx, row); err != nil {
		return fmt.Errorf("upsert subscription: %w", err)
	}
	return a.writePlan(ctx, ns, event.ID, "stripe")
}

// applySubscriptionUpsert handles customer.subscription.created/updated: the
// full subscription object is already in the event payload, no fetch needed.
//
// OUT-OF-ORDER DELIVERY. Stripe does not guarantee event order, so a
// customer.subscription.updated(active) can arrive after the
// customer.subscription.deleted that ended the same subscription. Applied
// as-is it would flip the row back to active and the plan back to pro, and
// with no further events coming for a dead subscription, it would stay that
// way. Terminal statuses are therefore sticky: once the stored row is
// terminal (see IsTerminalStatus), a non-terminal payload for it is dropped
// as stale. Stripe never reactivates a terminal subscription, so a
// non-terminal payload for one can only be an old snapshot. Other
// reorderings (active vs past_due) are not terminal and are left to the
// periodic reconcile, which reads Stripe's live state.
func (a *Applier) applySubscriptionUpsert(ctx context.Context, event stripe.Event) error {
	var sub stripe.Subscription
	if err := json.Unmarshal(event.Data.Raw, &sub); err != nil {
		return fmt.Errorf("decode subscription: %w", err)
	}
	ns, err := a.namespaceForSubscription(ctx, &sub)
	if err != nil {
		return fmt.Errorf("resolve namespace for subscription %s: %w", sub.ID, err)
	}
	if ns == "" {
		// Garbage or foreign subscription: log and treat as handled rather
		// than making Stripe retry forever on something we can never resolve.
		log.WarnContext(ctx, "billing: subscription event with unresolved namespace, dropping",
			"event", event.ID, "type", event.Type, "subscription", sub.ID)
		return nil
	}
	if owned, err := a.customerOwns(ctx, ns, subscriptionCustomerID(&sub)); err != nil {
		return err
	} else if !owned {
		log.WarnContext(ctx, "billing: subscription event for a customer the namespace does not own, dropping",
			"event", event.ID, "type", event.Type, "subscription", sub.ID, "namespace", ns)
		return nil
	}
	if !IsTerminalStatus(string(sub.Status)) {
		stored, err := a.store.Subscription(ctx, sub.ID)
		if err != nil {
			return fmt.Errorf("load subscription %s: %w", sub.ID, err)
		}
		if stored != nil && IsTerminalStatus(stored.Status) {
			log.InfoContext(ctx, "billing: stale event for an ended subscription, dropping",
				"event", event.ID, "type", event.Type, "subscription", sub.ID,
				"stored_status", stored.Status, "event_status", sub.Status)
			return nil
		}
	}
	row := subscriptionFromStripe(ns, &sub)
	if err := a.store.UpsertSubscription(ctx, row); err != nil {
		return fmt.Errorf("upsert subscription: %w", err)
	}
	return a.writePlan(ctx, ns, event.ID, "stripe")
}

// applySubscriptionDeleted handles customer.subscription.deleted: the row is
// upserted with status forced to canceled (rather than trusting whatever the
// payload's own status field says) since that's the semantic meaning of this
// event regardless of payload contents.
func (a *Applier) applySubscriptionDeleted(ctx context.Context, event stripe.Event) error {
	var sub stripe.Subscription
	if err := json.Unmarshal(event.Data.Raw, &sub); err != nil {
		return fmt.Errorf("decode subscription: %w", err)
	}
	ns, err := a.namespaceForSubscription(ctx, &sub)
	if err != nil {
		return fmt.Errorf("resolve namespace for subscription %s: %w", sub.ID, err)
	}
	if ns == "" {
		log.WarnContext(ctx, "billing: subscription.deleted with unresolved namespace, dropping",
			"event", event.ID, "subscription", sub.ID)
		return nil
	}
	if owned, err := a.customerOwns(ctx, ns, subscriptionCustomerID(&sub)); err != nil {
		return err
	} else if !owned {
		log.WarnContext(ctx, "billing: subscription.deleted for a customer the namespace does not own, dropping",
			"event", event.ID, "subscription", sub.ID, "namespace", ns)
		return nil
	}
	row := subscriptionFromStripe(ns, &sub)
	row.Status = string(stripe.SubscriptionStatusCanceled)
	if err := a.store.UpsertSubscription(ctx, row); err != nil {
		return fmt.Errorf("upsert subscription: %w", err)
	}
	return a.writePlan(ctx, ns, event.ID, "stripe")
}

// applyPaymentFailed starts (or, on a retried failure, no-ops) a 14-day grace
// window on the invoice's subscription. No plan write: entitlements hold
// through grace regardless of status (see tierForStatus).
func (a *Applier) applyPaymentFailed(ctx context.Context, event stripe.Event) error {
	var inv stripe.Invoice
	if err := json.Unmarshal(event.Data.Raw, &inv); err != nil {
		return fmt.Errorf("decode invoice: %w", err)
	}
	subID := subscriptionIDFromInvoice(&inv)
	if subID == "" {
		log.WarnContext(ctx, "billing: invoice.payment_failed with no subscription, dropping",
			"event", event.ID, "invoice", inv.ID)
		return nil
	}
	sub, err := a.store.Subscription(ctx, subID)
	if err != nil {
		return fmt.Errorf("load subscription %s: %w", subID, err)
	}
	if sub == nil {
		log.WarnContext(ctx, "billing: invoice.payment_failed for unknown subscription, dropping",
			"event", event.ID, "subscription", subID)
		return nil
	}
	if owned, err := a.customerOwns(ctx, sub.Namespace, invoiceCustomerID(&inv)); err != nil {
		return err
	} else if !owned {
		log.WarnContext(ctx, "billing: invoice.payment_failed for a customer the namespace does not own, dropping",
			"event", event.ID, "subscription", subID, "namespace", sub.Namespace)
		return nil
	}
	until := time.Now().UTC().Add(gracePeriod)
	if err := a.store.SetGrace(ctx, subID, until); err != nil {
		return fmt.Errorf("set grace for subscription %s: %w", subID, err)
	}
	return nil
}

// applyInvoicePaid clears any grace window and re-asserts the plan (pro,
// typically) using the subscription's last-known status: recovery from
// past_due/unpaid maps to the same "pro" tier already in force, so this is
// idempotent whether or not a customer.subscription.updated event has landed
// yet to flip the stored status back to active.
func (a *Applier) applyInvoicePaid(ctx context.Context, event stripe.Event) error {
	var inv stripe.Invoice
	if err := json.Unmarshal(event.Data.Raw, &inv); err != nil {
		return fmt.Errorf("decode invoice: %w", err)
	}
	subID := subscriptionIDFromInvoice(&inv)
	if subID == "" {
		log.WarnContext(ctx, "billing: invoice.paid with no subscription, dropping",
			"event", event.ID, "invoice", inv.ID)
		return nil
	}
	sub, err := a.store.Subscription(ctx, subID)
	if err != nil {
		return fmt.Errorf("load subscription %s: %w", subID, err)
	}
	if sub == nil {
		log.WarnContext(ctx, "billing: invoice.paid for unknown subscription, no plan write",
			"event", event.ID, "subscription", subID)
		return nil
	}
	if owned, err := a.customerOwns(ctx, sub.Namespace, invoiceCustomerID(&inv)); err != nil {
		return err
	} else if !owned {
		log.WarnContext(ctx, "billing: invoice.paid for a customer the namespace does not own, dropping",
			"event", event.ID, "subscription", subID, "namespace", sub.Namespace)
		return nil
	}
	if err := a.store.ClearGrace(ctx, subID); err != nil {
		return fmt.Errorf("clear grace for subscription %s: %w", subID, err)
	}
	return a.writePlan(ctx, sub.Namespace, event.ID, "stripe")
}

// namespaceForSubscription resolves a subscription event's namespace: prefer
// the "namespace" metadata key stamped at Checkout creation (issue #181),
// falling back to the billing_customers mapping recorded by an earlier
// checkout.session.completed (or subscription) event -- e.g. a subscription
// edited directly in the Stripe dashboard won't carry our metadata. Returns
// "" (not an error) when neither source resolves anything.
func (a *Applier) namespaceForSubscription(ctx context.Context, sub *stripe.Subscription) (string, error) {
	if ns := sub.Metadata["namespace"]; ns != "" {
		return ns, nil
	}
	if sub.Customer == nil || sub.Customer.ID == "" {
		return "", nil
	}
	cust, err := a.store.CustomerByStripeID(ctx, sub.Customer.ID)
	if err != nil {
		return "", err
	}
	if cust == nil {
		return "", nil
	}
	return cust.Namespace, nil
}

// customerOwns reports whether customerID is ns's CURRENT Stripe customer
// (its billing_customers row). Every subscription and invoice event must
// pass it before it touches ns's rows or plan, and so must the reconciler's
// plan writes.
//
// Why: billing rows are keyed by the namespace STRING, and freed handles can
// be claimed again. A subscription that resolves to ns by its "namespace"
// metadata (or by a stale row) may belong to a deleted account that used to
// own the handle; applying it would let a late subscription.deleted write
// free over the new owner's Pro, or a still-billing old subscription keep
// the new owner on Pro for free. No row, or a different customer, is not
// ours: callers drop the event as handled rather than letting Stripe retry
// something that will never resolve.
//
// The first checkout still works: StartCheckout records the customer before
// the session exists, and applyCheckoutCompleted upserts it before any
// subscription event is checked against it.
func (a *Applier) customerOwns(ctx context.Context, ns, customerID string) (bool, error) {
	return customerOwnsNamespace(ctx, a.store, ns, customerID)
}

// customerOwnsNamespace is customerOwns for callers without an Applier (the
// Reconciler).
func customerOwnsNamespace(ctx context.Context, store *Store, ns, customerID string) (bool, error) {
	if customerID == "" {
		return false, nil
	}
	cust, err := store.CustomerByNamespace(ctx, ns)
	if err != nil {
		return false, fmt.Errorf("load customer for %s: %w", ns, err)
	}
	return cust != nil && cust.StripeCustomerID == customerID, nil
}

// subscriptionCustomerID is the subscription's customer id, "" when absent.
func subscriptionCustomerID(sub *stripe.Subscription) string {
	if sub.Customer == nil {
		return ""
	}
	return sub.Customer.ID
}

// invoiceCustomerID is the invoice's customer id, "" when absent.
func invoiceCustomerID(inv *stripe.Invoice) string {
	if inv.Customer == nil {
		return ""
	}
	return inv.Customer.ID
}

// subscriptionIDFromInvoice extracts the subscription ID that generated an
// invoice. In the pinned stripe-go API version (2025-08-27.basil) this lives
// at invoice.parent.subscription_details.subscription, not a top-level
// "subscription" field (that moved in earlier API versions already gone from
// this SDK). Returns "" for an invoice with no subscription parent (e.g. a
// one-off invoice item), which is not an error.
func subscriptionIDFromInvoice(inv *stripe.Invoice) string {
	if inv.Parent == nil || inv.Parent.SubscriptionDetails == nil || inv.Parent.SubscriptionDetails.Subscription == nil {
		return ""
	}
	return inv.Parent.SubscriptionDetails.Subscription.ID
}

// subscriptionFromStripe builds a store Subscription row from a Stripe
// subscription object. Reads price/quantity/current_period_end off the
// first subscription item: in this API version those moved from top-level
// subscription fields onto each item, and our one SKU is always
// single-item, so item[0] is authoritative. Quantity defaults to 1 (the
// column's own DB default) if a subscription somehow has no items.
func subscriptionFromStripe(ns string, sub *stripe.Subscription) Subscription {
	row := Subscription{
		ID:         sub.ID,
		Namespace:  ns,
		Status:     string(sub.Status),
		Quantity:   1,
		CustomerID: subscriptionCustomerID(sub),
	}
	if sub.Items != nil && len(sub.Items.Data) > 0 {
		item := sub.Items.Data[0]
		row.Quantity = int(item.Quantity)
		if item.Price != nil {
			row.PriceID = item.Price.ID
		}
		if item.CurrentPeriodEnd > 0 {
			row.CurrentPeriodEnd = time.Unix(item.CurrentPeriodEnd, 0).UTC()
		}
	}
	return row
}

// IsTerminalStatus reports whether a Stripe subscription status is one the
// subscription can never leave: canceled, or incomplete_expired (the first
// payment never succeeded). Stripe starts a new subscription rather than
// reactivating either, which is what lets the applier treat a non-terminal
// payload for a terminal row as stale, the periodic reconcile skip terminal
// rows without asking Stripe, and account deletion leave them alone.
func IsTerminalStatus(status string) bool {
	switch stripe.SubscriptionStatus(status) {
	case stripe.SubscriptionStatusCanceled, stripe.SubscriptionStatusIncompleteExpired:
		return true
	}
	return false
}

// tierForStatus maps a Stripe subscription status to the tier it grants.
// past_due/unpaid still hold pro entitlements -- the 14-day grace window
// (invoice.payment_failed) and the wave-3 sweeper are what eventually drop a
// namespace to free, not the subscription status by itself. Any other
// status (canceled, incomplete_expired, incomplete, paused, ...) grants free.
func tierForStatus(status string) plans.Tier {
	switch stripe.SubscriptionStatus(status) {
	case stripe.SubscriptionStatusActive, stripe.SubscriptionStatusTrialing,
		stripe.SubscriptionStatusPastDue, stripe.SubscriptionStatusUnpaid:
		return plans.TierPro
	default:
		return plans.TierFree
	}
}

// writePlan resolves ns's plan owner and re-asserts the tier ns's
// subscriptions imply (namespaceTier), skipping the write entirely for any
// existing manual grant. Shared by webhook apply and Reconciler.Run, both in
// this package; callers upsert the subscription row the event is about
// first, so the tier reflects it.
//
// The tier is derived from ALL of the namespace's subscriptions, never from
// the one status an event carries: after a cancel and re-subscribe, a late
// event (or a reconcile fix) for the OLD subscription would otherwise write
// free over the new live one.
//
// actorULID identifies who is driving this write for the admin_audit
// plan.set row: "stripe" for every webhook call site in this file,
// "reconcile" for Reconciler.Run's fix path. Kept distinct from eventID
// (which stays "stripe"'s own event ID, or the literal "reconcile" that
// Reconciler.Run already passes) so the audit row's actor field alone --
// not just its nested "event" detail -- can tell a genuine Stripe webhook
// write apart from an admin-triggered reconcile fix.
//
// plans.Store.Info's exists return is the only reliable way to tell "no
// account_plans row at all" (fine for Stripe to write -- every namespace's
// first purchase must go through) apart from an explicit admin row that
// happens to sit at (free, manual), e.g. a fraud-freeze via `gsadmin plan
// set ns free`, which must never be silently re-promoted by a later Stripe
// event. So the guard blocks on exists && managedBy == manual, regardless
// of the row's current tier.
//
// ns may no longer resolve to a live user or org (e.g. the owning account
// was deleted after the subscription was created, leaving a dangling
// billing_customers mapping); that is a permanent condition, not a
// transient failure, so it is logged and treated as handled rather than
// propagated as a retryable error -- matching this file's other
// unresolved-namespace paths.
func (a *Applier) writePlan(ctx context.Context, ns, eventID, actorULID string) error {
	owner, err := a.plans.ResolveOwner(ctx, ns)
	if errors.Is(err, plans.ErrNamespaceNotFound) {
		log.WarnContext(ctx, "billing: namespace no longer resolves, dropping plan write",
			"namespace", ns, "event", eventID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve owner for namespace %s: %w", ns, err)
	}
	tier, err := a.namespaceTier(ctx, ns)
	if err != nil {
		return err
	}
	curTier, managedBy, exists, err := a.plans.Info(ctx, owner.Handle)
	if err != nil {
		return fmt.Errorf("plan info for %s: %w", owner.Handle, err)
	}
	if exists && managedBy == plans.ManagedManual {
		log.InfoContext(ctx, "billing: namespace has a manual plan grant, skipping stripe-driven write",
			"namespace", owner.Handle, "current_tier", curTier, "event", eventID)
		// The stored row is untouched, but the event that got us here (e.g. a
		// ClearGrace on invoice.paid) may still have changed the EFFECTIVE
		// answer, so the sink fires on skips too -- see PlanChangedFunc.
		if a.planChanged != nil {
			a.planChanged(owner.Handle)
		}
		return nil
	}
	if managedBy == plans.ManagedStripe && curTier == tier {
		// Already correct: no write, no audit noise. Still notify -- with the
		// stored row at pro/stripe under past_due, the ClearGrace that
		// preceded this call is exactly what flipped Effective back from the
		// defensive free answer (see PlanChangedFunc).
		if a.planChanged != nil {
			a.planChanged(owner.Handle)
		}
		return nil
	}
	if err := a.plans.SetManaged(ctx, owner.Handle, tier, plans.ManagedStripe); err != nil {
		return fmt.Errorf("set plan for %s: %w", owner.Handle, err)
	}
	if a.planChanged != nil {
		a.planChanged(owner.Handle)
	}
	if a.audit != nil {
		a.audit(ctx, actorULID, "plan.set", "namespace", owner.Handle, map[string]any{"tier": tier, "event": eventID})
	}
	a.captureSubscriptionTransition(owner, curTier, tier)
	return nil
}

// namespaceTier is Store.NamespaceTier at the current time: the tier all of
// ns's subscriptions billed to its current customer grant together.
func (a *Applier) namespaceTier(ctx context.Context, ns string) (plans.Tier, error) {
	return a.store.NamespaceTier(ctx, ns, time.Now())
}

// captureSubscriptionTransition emits a subscription lifecycle analytics event
// for a real tier change written by Stripe. It fires only on a crossing of the
// paid boundary: free -> pro is subscription_activated, pro -> free is
// subscription_canceled; anything else (including the first write that lands a
// namespace on free) is a no-op. Called only after SetManaged succeeds, so a
// skipped no-op or manual-guard write emits nothing. Distinct id is the plan
// owner handle -- the webhook path has no acting user.
func (a *Applier) captureSubscriptionTransition(owner plans.Owner, from, to plans.Tier) {
	if a.capture == nil {
		return
	}
	var event string
	switch {
	case from == plans.TierFree && to == plans.TierPro:
		event = "subscription_activated"
	case from == plans.TierPro && to == plans.TierFree:
		event = "subscription_canceled"
	default:
		return
	}
	a.capture(owner.Handle, event, map[string]any{
		"namespace_kind": owner.Kind,
		"from_tier":      string(from),
		"to_tier":        string(to),
	})
}
