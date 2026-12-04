package billing

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// --- test doubles -----------------------------------------------------

// planRow is a fakePlanWriter row: the tier stored under an owner handle and
// who manages it.
type planRow struct {
	tier      plans.Tier
	managedBy string
}

// setCall records one SetManaged invocation for assertions.
type setCall struct {
	key       string
	tier      plans.Tier
	managedBy string
}

// fakePlanWriter is a scriptable, in-memory PlanWriter: lets Applier tests
// assert exact tier/managed_by effects and force lookup failures without a
// real plans.Store/DB. Info's zero-value default (free, manual, exists=false,
// nil error) mirrors plans.Store.Info's documented behavior for a namespace
// with no account_plans row -- see TestWritePlanFirstPurchaseNotBlockedByNoRow.
type fakePlanWriter struct {
	owners     map[string]plans.Owner // ns -> owner; defaults to owner==ns, kind=user
	rows       map[string]planRow     // owner handle -> current row
	resolveErr error
	infoErr    error
	setErr     error
	setCalls   []setCall
}

func (f *fakePlanWriter) ResolveOwner(ctx context.Context, ns string) (plans.Owner, error) {
	if f.resolveErr != nil {
		return plans.Owner{}, f.resolveErr
	}
	if o, ok := f.owners[ns]; ok {
		return o, nil
	}
	return plans.Owner{Handle: ns, Kind: "user"}, nil
}

func (f *fakePlanWriter) Info(ctx context.Context, key string) (plans.Tier, string, bool, error) {
	if f.infoErr != nil {
		return "", "", false, f.infoErr
	}
	if row, ok := f.rows[key]; ok {
		return row.tier, row.managedBy, true, nil
	}
	return plans.TierFree, plans.ManagedManual, false, nil
}

func (f *fakePlanWriter) SetManaged(ctx context.Context, key string, tier plans.Tier, managedBy string) error {
	if f.setErr != nil {
		return f.setErr
	}
	if f.rows == nil {
		f.rows = map[string]planRow{}
	}
	f.rows[key] = planRow{tier: tier, managedBy: managedBy}
	f.setCalls = append(f.setCalls, setCall{key: key, tier: tier, managedBy: managedBy})
	return nil
}

// auditCall records one AuditFunc invocation.
type auditCall struct {
	actor, action, targetType, targetID string
	args                                map[string]any
}

func newAuditRecorder() (AuditFunc, *[]auditCall) {
	calls := &[]auditCall{}
	fn := func(ctx context.Context, actor, action, targetType, targetID string, args map[string]any) {
		*calls = append(*calls, auditCall{actor, action, targetType, targetID, args})
	}
	return fn, calls
}

// captureCall records one CaptureFunc (analytics) invocation.
type captureCall struct {
	distinctID string
	event      string
	props      map[string]any
}

func newCaptureRecorder() (CaptureFunc, *[]captureCall) {
	calls := &[]captureCall{}
	fn := func(distinctID, event string, props map[string]any) {
		*calls = append(*calls, captureCall{distinctID, event, props})
	}
	return fn, calls
}

func fakeFetcher(sub *stripe.Subscription, err error) SubscriptionFetcher {
	return func(ctx context.Context, id string) (*stripe.Subscription, error) {
		return sub, err
	}
}

func mustEvent(id string, typ stripe.EventType, objJSON string) stripe.Event {
	return stripe.Event{
		ID:   id,
		Type: typ,
		Data: &stripe.EventData{Raw: json.RawMessage(objJSON)},
	}
}

// ownCustomer records custID as ns's current Stripe customer, the
// ownership every subscription and invoice event is checked against
// (Applier.customerOwns).
func ownCustomer(t *testing.T, store *Store, ns, custID string) {
	t.Helper()
	if err := store.UpsertCustomer(context.Background(), Customer{Namespace: ns, StripeCustomerID: custID}); err != nil {
		t.Fatalf("UpsertCustomer(%s, %s): %v", ns, custID, err)
	}
}

// --- tests --------------------------------------------------------------

func TestApplyCheckoutSessionCompleted(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{}
	auditFn, calls := newAuditRecorder()
	periodEnd := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
	fetched := &stripe.Subscription{
		ID:     "sub_1",
		Status: stripe.SubscriptionStatusActive,
		Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{
			Quantity: 3, Price: &stripe.Price{ID: "price_pro_monthly"}, CurrentPeriodEnd: periodEnd.Unix(),
		}}},
	}
	applier := NewApplier(store, pw, auditFn, fakeFetcher(fetched, nil))

	event := mustEvent("evt_checkout_1", stripe.EventTypeCheckoutSessionCompleted,
		`{"id":"cs_1","client_reference_id":"acme","customer":"cus_1","subscription":"sub_1"}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	cust, err := store.CustomerByNamespace(ctx, "acme")
	if err != nil || cust == nil || cust.StripeCustomerID != "cus_1" {
		t.Fatalf("CustomerByNamespace(acme) = %+v, %v; want cus_1", cust, err)
	}
	sub, err := store.Subscription(ctx, "sub_1")
	if err != nil || sub == nil {
		t.Fatalf("Subscription(sub_1) = %+v, %v", sub, err)
	}
	if sub.Namespace != "acme" || sub.Status != "active" || sub.PriceID != "price_pro_monthly" || sub.Quantity != 3 {
		t.Errorf("Subscription = %+v; want namespace=acme status=active price=price_pro_monthly quantity=3", *sub)
	}
	if !sub.CurrentPeriodEnd.Equal(periodEnd) {
		t.Errorf("CurrentPeriodEnd = %v; want %v", sub.CurrentPeriodEnd, periodEnd)
	}
	if row, ok := pw.rows["acme"]; !ok || row.tier != plans.TierPro || row.managedBy != plans.ManagedStripe {
		t.Errorf("plan row = %+v, %v; want pro/stripe", row, ok)
	}
	if len(*calls) != 1 {
		t.Fatalf("audit calls = %d; want 1", len(*calls))
	}
	if c := (*calls)[0]; c.action != "plan.set" || c.targetType != "namespace" || c.targetID != "acme" || c.args["tier"] != plans.TierPro {
		t.Errorf("audit call = %+v; want plan.set/namespace/acme/tier=pro", c)
	}
}

// checkout.session.completed forgets the namespace's recorded open session
// when it is the one that completed, and leaves a newer one alone: a later
// checkout must still be able to expire a session that is still payable.
func TestApplyCheckoutSessionCompletedClearsRecordedSession(t *testing.T) {
	fetched := &stripe.Subscription{ID: "sub_1", Status: stripe.SubscriptionStatusActive}
	for _, tc := range []struct {
		name     string
		recorded string
		want     string
	}{
		{"completed session is forgotten", "cs_1", ""},
		{"newer session is kept", "cs_2", "cs_2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := NewStore(dbtest.Open(t))
			if _, err := store.SwapCheckoutSession(ctx, "acme", tc.recorded); err != nil {
				t.Fatalf("SwapCheckoutSession: %v", err)
			}
			applier := NewApplier(store, &fakePlanWriter{}, nil, fakeFetcher(fetched, nil))
			event := mustEvent("evt_checkout_1", stripe.EventTypeCheckoutSessionCompleted,
				`{"id":"cs_1","client_reference_id":"acme","customer":"cus_1","subscription":"sub_1"}`)
			if err := applier.Apply(ctx, event); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if got, err := store.CheckoutSession(ctx, "acme"); err != nil || got != tc.want {
				t.Errorf("CheckoutSession(acme) = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestApplyCheckoutSessionCompletedMissingClientReference(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, fakeFetcher(nil, errors.New("should not be called")))

	event := mustEvent("evt_checkout_2", stripe.EventTypeCheckoutSessionCompleted,
		`{"id":"cs_2","customer":"cus_2","subscription":"sub_2"}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v; want nil (unresolvable namespace is handled, not an error)", err)
	}
	if cust, _ := store.CustomerByStripeID(ctx, "cus_2"); cust != nil {
		t.Errorf("customer was written despite missing client_reference_id: %+v", cust)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("plan write happened despite missing namespace: %+v", pw.setCalls)
	}
}

func TestApplySubscriptionCreatedWithMetadataNamespace(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_10")
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, nil)

	event := mustEvent("evt_sub_created_1", stripe.EventTypeCustomerSubscriptionCreated,
		`{"id":"sub_10","customer":"cus_10","status":"trialing","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":2,"price":{"id":"price_pro_annual"},"current_period_end":1755388800}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	sub, err := store.Subscription(ctx, "sub_10")
	if err != nil || sub == nil || sub.Namespace != "acme" || sub.Status != "trialing" || sub.Quantity != 2 {
		t.Fatalf("Subscription = %+v, %v; want namespace=acme status=trialing quantity=2", sub, err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierPro || row.managedBy != plans.ManagedStripe {
		t.Errorf("plan row = %+v; want pro/stripe (trialing grants pro)", row)
	}
}

func TestApplySubscriptionUpdatedFallsBackToCustomerMapping(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	if err := store.UpsertCustomer(ctx, Customer{Namespace: "acme", StripeCustomerID: "cus_20"}); err != nil {
		t.Fatalf("seed UpsertCustomer: %v", err)
	}
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, nil)

	// No metadata.namespace: must fall back to the billing_customers mapping.
	event := mustEvent("evt_sub_updated_1", stripe.EventTypeCustomerSubscriptionUpdated,
		`{"id":"sub_20","customer":"cus_20","status":"past_due","items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	sub, err := store.Subscription(ctx, "sub_20")
	if err != nil || sub == nil || sub.Namespace != "acme" {
		t.Fatalf("Subscription = %+v, %v; want namespace=acme via customer fallback", sub, err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierPro {
		t.Errorf("plan row = %+v; want pro (past_due still holds entitlements)", row)
	}
}

func TestApplySubscriptionEventUnresolvedNamespaceIsHandledNotErrored(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, nil)

	event := mustEvent("evt_sub_orphan", stripe.EventTypeCustomerSubscriptionUpdated,
		`{"id":"sub_orphan","customer":"cus_orphan","status":"active","items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v; want nil (garbage subscription treated as handled)", err)
	}
	if sub, _ := store.Subscription(ctx, "sub_orphan"); sub != nil {
		t.Errorf("subscription row written despite unresolved namespace: %+v", sub)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("plan write happened despite unresolved namespace: %+v", pw.setCalls)
	}
}

func TestApplySubscriptionDeleted(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_30")
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	auditFn, calls := newAuditRecorder()
	applier := NewApplier(store, pw, auditFn, nil)

	event := mustEvent("evt_sub_deleted_1", stripe.EventTypeCustomerSubscriptionDeleted,
		`{"id":"sub_30","customer":"cus_30","status":"active","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	sub, err := store.Subscription(ctx, "sub_30")
	if err != nil || sub == nil || sub.Status != "canceled" {
		t.Fatalf("Subscription = %+v, %v; want status=canceled (forced regardless of payload status)", sub, err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierFree {
		t.Errorf("plan row = %+v; want free after deletion", row)
	}
	if len(*calls) != 1 {
		t.Fatalf("audit calls = %d; want 1", len(*calls))
	}
}

// Stripe does not order events, so a customer.subscription.updated snapshot
// taken while the subscription was still live can arrive after the event
// that ended it. Terminal statuses are sticky: the stale snapshot writes
// neither the row nor the plan. Non-terminal reorderings still apply as they
// arrive (the periodic reconcile settles those against Stripe's live state).
func TestApplySubscriptionUpdatedAfterTerminalIsDropped(t *testing.T) {
	for _, tc := range []struct {
		name       string
		first      stripe.EventType
		firstBody  string
		lateStatus string
		wantStatus string
		wantTier   plans.Tier
	}{
		{
			name:       "active after deleted",
			first:      stripe.EventTypeCustomerSubscriptionDeleted,
			firstBody:  `"status":"canceled"`,
			lateStatus: "active",
			wantStatus: "canceled",
			wantTier:   plans.TierFree,
		},
		{
			name:       "incomplete after incomplete_expired",
			first:      stripe.EventTypeCustomerSubscriptionUpdated,
			firstBody:  `"status":"incomplete_expired"`,
			lateStatus: "incomplete",
			wantStatus: "incomplete_expired",
			wantTier:   plans.TierFree,
		},
		{
			name:       "non-terminal reorder still applies",
			first:      stripe.EventTypeCustomerSubscriptionUpdated,
			firstBody:  `"status":"past_due"`,
			lateStatus: "active",
			wantStatus: "active",
			wantTier:   plans.TierPro,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := NewStore(dbtest.Open(t))
			ownCustomer(t, store, "acme", "cus_50")
			pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
			applier := NewApplier(store, pw, nil, nil)
			body := func(status string) string {
				return `{"id":"sub_50","customer":"cus_50",` + status + `,"metadata":{"namespace":"acme"},` +
					`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`
			}
			if err := applier.Apply(ctx, mustEvent("evt_first", tc.first, body(tc.firstBody))); err != nil {
				t.Fatalf("Apply first: %v", err)
			}
			writesBefore := len(pw.setCalls)
			late := mustEvent("evt_late", stripe.EventTypeCustomerSubscriptionUpdated, body(`"status":"`+tc.lateStatus+`"`))
			if err := applier.Apply(ctx, late); err != nil {
				t.Fatalf("Apply late: %v", err)
			}
			sub, err := store.Subscription(ctx, "sub_50")
			if err != nil || sub == nil || sub.Status != tc.wantStatus {
				t.Fatalf("Subscription = %+v, %v; want status %s", sub, err, tc.wantStatus)
			}
			if row := pw.rows["acme"]; row.tier != tc.wantTier {
				t.Errorf("plan row = %+v; want %s", row, tc.wantTier)
			}
			if tc.wantTier == plans.TierFree && len(pw.setCalls) != writesBefore {
				t.Errorf("stale event wrote the plan: %+v", pw.setCalls[writesBefore:])
			}
		})
	}
}

func TestApplyInvoicePaymentFailedSetsGraceOnce(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_inv")
	if err := store.UpsertSubscription(ctx, Subscription{ID: "sub_40", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, nil)

	event1 := mustEvent("evt_invoice_failed_1", stripe.EventTypeInvoicePaymentFailed,
		`{"customer":"cus_inv","id":"in_1","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_40"}}}`)
	if err := applier.Apply(ctx, event1); err != nil {
		t.Fatalf("Apply (first failure): %v", err)
	}
	sub, err := store.Subscription(ctx, "sub_40")
	if err != nil || sub == nil || sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription after first failure = %+v, %v; want a grace window set", sub, err)
	}
	firstGrace := sub.GraceUntil
	if len(pw.setCalls) != 0 {
		t.Errorf("plan write happened on payment_failed: %+v", pw.setCalls)
	}

	// A second, distinct failed-invoice event on the same subscription must
	// not push the deadline out.
	event2 := mustEvent("evt_invoice_failed_2", stripe.EventTypeInvoicePaymentFailed,
		`{"customer":"cus_inv","id":"in_2","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_40"}}}`)
	if err := applier.Apply(ctx, event2); err != nil {
		t.Fatalf("Apply (second failure): %v", err)
	}
	sub, err = store.Subscription(ctx, "sub_40")
	if err != nil || sub == nil || !sub.GraceUntil.Equal(firstGrace) {
		t.Fatalf("GraceUntil after second failure = %+v, %v; want unchanged %v", sub, err, firstGrace)
	}
}

func TestApplyInvoicePaidClearsGraceAndReassertsPlan(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_inv")
	if err := store.UpsertSubscription(ctx, Subscription{ID: "sub_50", Namespace: "acme", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}
	if err := store.SetGrace(ctx, "sub_50", time.Now().Add(10*24*time.Hour)); err != nil {
		t.Fatalf("seed grace: %v", err)
	}
	// Simulate a namespace that had already been dropped to free (e.g. by a
	// prior grace-expiry sweep) so the reassertion is an observable change.
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierFree, managedBy: plans.ManagedStripe}}}
	auditFn, calls := newAuditRecorder()
	applier := NewApplier(store, pw, auditFn, nil)

	event := mustEvent("evt_invoice_paid_1", stripe.EventTypeInvoicePaid,
		`{"customer":"cus_inv","id":"in_3","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_50"}}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	sub, err := store.Subscription(ctx, "sub_50")
	if err != nil || sub == nil || !sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription after invoice.paid = %+v, %v; want grace cleared", sub, err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierPro {
		t.Errorf("plan row = %+v; want reasserted to pro", row)
	}
	if len(*calls) != 1 {
		t.Errorf("audit calls = %d; want 1 (tier actually changed free -> pro)", len(*calls))
	}
}

func TestApplyManualManagedNamespaceKeepsPlanButUpdatesSubscription(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_60")
	// An admin comp: pro, manual. Must survive Stripe activity untouched.
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierMax, managedBy: plans.ManagedManual}}}
	applier := NewApplier(store, pw, nil, nil)

	event := mustEvent("evt_sub_manual_1", stripe.EventTypeCustomerSubscriptionUpdated,
		`{"id":"sub_60","customer":"cus_60","status":"canceled","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// billing_subscriptions still reflects reality...
	sub, err := store.Subscription(ctx, "sub_60")
	if err != nil || sub == nil || sub.Status != "canceled" {
		t.Fatalf("Subscription = %+v, %v; want status=canceled recorded regardless of manual plan", sub, err)
	}
	// ...but account_plans (via the fake) was never touched.
	if row := pw.rows["acme"]; row.tier != plans.TierMax || row.managedBy != plans.ManagedManual {
		t.Errorf("plan row = %+v; want untouched max/manual", row)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("SetManaged called despite manual comp: %+v", pw.setCalls)
	}
}

// TestWritePlanFirstPurchaseNotBlockedByNoRow pins the fix for a gap between
// the issue spec ("if managed_by == manual, do not write") and
// plans.Store.Info's documented behavior for a namespace with no
// account_plans row at all: Info returns (TierFree, ManagedManual, nil) for
// that case too, indistinguishable from an explicit admin free+manual
// comp. Guarding on managed_by alone would silently block every namespace's
// first-ever Stripe purchase. The Applier only treats a manual row as
// protected when it is NOT sitting at free (see WritePlan's comment).
func TestWritePlanFirstPurchaseNotBlockedByNoRow(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{} // no rows at all: brand new namespace
	applier := NewApplier(store, pw, nil, fakeFetcher(&stripe.Subscription{
		ID: "sub_70", Status: stripe.SubscriptionStatusActive,
		Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{Quantity: 1, Price: &stripe.Price{ID: "price_pro_monthly"}}}},
	}, nil))

	event := mustEvent("evt_checkout_first", stripe.EventTypeCheckoutSessionCompleted,
		`{"id":"cs_70","client_reference_id":"newco","customer":"cus_70","subscription":"sub_70"}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if row, ok := pw.rows["newco"]; !ok || row.tier != plans.TierPro || row.managedBy != plans.ManagedStripe {
		t.Fatalf("plan row = %+v, %v; want pro/stripe -- first purchase must not be blocked", row, ok)
	}
}

// TestApplyManualFreezeAtFreeSurvivesStripeReassertion pins the fix for a gap
// where an explicit admin fraud-freeze to free (`gsadmin plan set ns free`,
// managed_by=manual) was indistinguishable from "no row at all" through
// plans.Store.Info's old 3-return signature: a subsequent Stripe event
// implying pro would silently re-promote the namespace, undoing the freeze
// with no error, warning, or audit trail. WritePlan now blocks on ANY
// existing manual row regardless of tier (see
// TestWritePlanFirstPurchaseNotBlockedByNoRow for the "no row at all" case,
// which must remain writable).
func TestApplyManualFreezeAtFreeSurvivesStripeReassertion(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_90")
	// An explicit admin freeze: free, manual -- NOT "no row".
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierFree, managedBy: plans.ManagedManual}}}
	applier := NewApplier(store, pw, nil, nil)

	// A stale/late subscription.updated implying pro must not undo the freeze.
	event := mustEvent("evt_sub_frozen_1", stripe.EventTypeCustomerSubscriptionUpdated,
		`{"id":"sub_90","customer":"cus_90","status":"active","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierFree || row.managedBy != plans.ManagedManual {
		t.Errorf("plan row = %+v; want unchanged free/manual (fraud freeze must survive)", row)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("SetManaged called despite manual freeze at free: %+v", pw.setCalls)
	}
}

func TestApplyUnhandledEventTypeIsANoOp(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, nil)

	event := mustEvent("evt_unhandled_1", "customer.updated", `{"id":"cus_1"}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v; want nil for an unhandled event type", err)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("unexpected plan write for unhandled event type: %+v", pw.setCalls)
	}
}

func TestApplyCheckoutSessionCompletedPropagatesResolveOwnerError(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{resolveErr: errors.New("db down")}
	applier := NewApplier(store, pw, nil, fakeFetcher(&stripe.Subscription{ID: "sub_80", Status: stripe.SubscriptionStatusActive}, nil))

	event := mustEvent("evt_checkout_err", stripe.EventTypeCheckoutSessionCompleted,
		`{"id":"cs_80","client_reference_id":"acme","customer":"cus_80","subscription":"sub_80"}`)
	if err := applier.Apply(ctx, event); err == nil {
		t.Fatal("Apply: want a propagated error when ResolveOwner fails")
	}
}

// TestApplyCheckoutSessionCompletedNamespaceNotFoundIsHandledNotErrored pins
// the fix for a permanently unresolvable namespace (e.g. the owning user/org
// was deleted, orphaning a billing_customers mapping) being treated as a
// transient error and propagated, causing Stripe to retry an event forever.
// Distinct from TestApplyCheckoutSessionCompletedPropagatesResolveOwnerError
// above, which uses a generic/transient-style error and must keep
// propagating.
func TestApplyCheckoutSessionCompletedNamespaceNotFoundIsHandledNotErrored(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{resolveErr: plans.ErrNamespaceNotFound}
	applier := NewApplier(store, pw, nil, fakeFetcher(&stripe.Subscription{ID: "sub_91", Status: stripe.SubscriptionStatusActive}, nil))

	event := mustEvent("evt_checkout_gone", stripe.EventTypeCheckoutSessionCompleted,
		`{"id":"cs_91","client_reference_id":"acme","customer":"cus_91","subscription":"sub_91"}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v; want nil (unresolvable namespace is handled, not an error)", err)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("plan write happened despite unresolved namespace: %+v", pw.setCalls)
	}
}

// TestApplyEmitsSubscriptionActivated pins the analytics capture on a real
// free -> pro crossing (a first purchase): subscription_activated, keyed by the
// plan owner handle, carrying the tier transition and namespace kind.
func TestApplyEmitsSubscriptionActivated(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	pw := &fakePlanWriter{} // no row: brand new namespace, resolves free
	captureFn, captured := newCaptureRecorder()
	applier := NewApplier(store, pw, nil, fakeFetcher(&stripe.Subscription{
		ID: "sub_a", Status: stripe.SubscriptionStatusActive,
		Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{Quantity: 1, Price: &stripe.Price{ID: "price_pro_monthly"}}}},
	}, nil)).WithCapture(captureFn)

	event := mustEvent("evt_activate", stripe.EventTypeCheckoutSessionCompleted,
		`{"id":"cs_a","client_reference_id":"acme","customer":"cus_a","subscription":"sub_a"}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(*captured) != 1 {
		t.Fatalf("capture calls = %d; want 1", len(*captured))
	}
	c := (*captured)[0]
	if c.event != "subscription_activated" || c.distinctID != "acme" {
		t.Errorf("capture = %+v; want subscription_activated for acme", c)
	}
	if c.props["from_tier"] != "free" || c.props["to_tier"] != "pro" || c.props["namespace_kind"] != "user" {
		t.Errorf("props = %+v; want free->pro, kind user", c.props)
	}
}

// TestApplyEmitsSubscriptionCanceled pins the capture on a real pro -> free
// crossing (subscription deleted): subscription_canceled.
func TestApplyEmitsSubscriptionCanceled(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_c")
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	captureFn, captured := newCaptureRecorder()
	applier := NewApplier(store, pw, nil, nil).WithCapture(captureFn)

	event := mustEvent("evt_cancel", stripe.EventTypeCustomerSubscriptionDeleted,
		`{"id":"sub_c","customer":"cus_c","status":"active","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(*captured) != 1 {
		t.Fatalf("capture calls = %d; want 1", len(*captured))
	}
	if c := (*captured)[0]; c.event != "subscription_canceled" || c.props["from_tier"] != "pro" || c.props["to_tier"] != "free" {
		t.Errorf("capture = %+v; want subscription_canceled pro->free", c)
	}
}

// TestApplyNoAnalyticsOnNoOpWrite proves the capture fires only on an actual
// tier change: a Stripe event that re-asserts the tier a namespace already
// holds writes nothing and emits nothing.
func TestApplyNoAnalyticsOnNoOpWrite(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_n")
	// Already pro/stripe; an active subscription.updated re-asserts pro (no-op).
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	captureFn, captured := newCaptureRecorder()
	applier := NewApplier(store, pw, nil, nil).WithCapture(captureFn)

	event := mustEvent("evt_noop", stripe.EventTypeCustomerSubscriptionUpdated,
		`{"id":"sub_n","customer":"cus_n","status":"active","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(*captured) != 0 {
		t.Errorf("capture calls = %d; want 0 (no tier change)", len(*captured))
	}
}

// TestApplyNoAnalyticsOnManualGrant proves a manual comp both blocks the plan
// write and emits no lifecycle event.
func TestApplyNoAnalyticsOnManualGrant(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_m")
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierMax, managedBy: plans.ManagedManual}}}
	captureFn, captured := newCaptureRecorder()
	applier := NewApplier(store, pw, nil, nil).WithCapture(captureFn)

	event := mustEvent("evt_manual", stripe.EventTypeCustomerSubscriptionDeleted,
		`{"id":"sub_m","customer":"cus_m","status":"canceled","metadata":{"namespace":"acme"},`+
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(*captured) != 0 {
		t.Errorf("capture calls = %d; want 0 (manual grant untouched)", len(*captured))
	}
}

// TestWritePlanFiresPlanChangedSinkOnWritesAndSkips pins the invalidation
// contract the API-rate entitlements cache depends on (#244): the sink fires
// with the plan OWNER handle whenever writePlan MAY have changed the
// handle's effective entitlements -- on a real stored-tier write, on the
// already-correct no-op (an invoice.paid ClearGrace changes the effective
// answer without touching the row), and on the manual-grant skip (same
// shape as the sweeper's manual-comp case). Spurious fires are free: the
// sink is an idempotent cache delete.
func TestWritePlanFiresPlanChangedSinkOnWritesAndSkips(t *testing.T) {
	ctx := context.Background()

	var changed []string
	record := func(handle string) { changed = append(changed, handle) }

	// Fresh namespace, active subscription: a real free -> pro write.
	store := NewStore(dbtest.Open(t))
	for _, ns := range []string{"alice", "bob"} {
		if err := store.UpsertSubscription(ctx, Subscription{ID: "sub_" + ns, Namespace: ns, Status: "active", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
			t.Fatal(err)
		}
	}
	pw := &fakePlanWriter{}
	a := NewApplier(store, pw, nil, nil).WithPlanChanged(record)
	if err := a.writePlan(ctx, "alice", "evt_pc_1", "stripe"); err != nil {
		t.Fatalf("writePlan: %v", err)
	}
	if len(changed) != 1 || changed[0] != "alice" {
		t.Fatalf("plan-changed calls = %v; want exactly [alice]", changed)
	}

	// Already stripe/pro at active: no row write, but grace state may have
	// changed the effective answer on the way here -- the sink still fires.
	if err := a.writePlan(ctx, "alice", "evt_pc_2", "stripe"); err != nil {
		t.Fatalf("writePlan (no-op): %v", err)
	}
	if len(changed) != 2 || changed[1] != "alice" {
		t.Fatalf("plan-changed calls after no-op skip = %v; want [alice alice]", changed)
	}

	// Manual grant: the stripe-driven write is skipped, the row untouched,
	// but the sink fires for the same effective-change reason.
	pw.rows["bob"] = planRow{tier: plans.TierFree, managedBy: plans.ManagedManual}
	if err := a.writePlan(ctx, "bob", "evt_pc_3", "stripe"); err != nil {
		t.Fatalf("writePlan (manual grant): %v", err)
	}
	if len(changed) != 3 || changed[2] != "bob" {
		t.Fatalf("plan-changed calls after manual-grant skip = %v; want [alice alice bob]", changed)
	}
	if len(pw.setCalls) != 1 {
		t.Fatalf("SetManaged calls = %+v; want exactly the one real write", pw.setCalls)
	}
}

// TestApplyInvoicePaidFiresPlanChangedSinkDespiteNoRowWrite pins the exact
// window from R636/01KZ: stored pro/stripe while the subscription sits at
// past_due with a grace row set. Once grace expires, the resolver's
// defensive branch answers free and a request can cache a free-shaped
// budget. invoice.paid then ClearGraces -- flipping the effective answer
// back to pro -- but writePlan takes the already-correct skip (past_due
// still maps to pro). The sink MUST fire anyway so the cached free budget
// drops instead of throttling a just-recovered payer for a full TTL.
func TestApplyInvoicePaidFiresPlanChangedSinkDespiteNoRowWrite(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_inv")
	if err := store.UpsertSubscription(ctx, Subscription{ID: "sub_70", Namespace: "acme", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}
	if err := store.SetGrace(ctx, "sub_70", time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("seed grace: %v", err)
	}
	// Stored row already pro/stripe: writePlan will take the already-correct
	// skip (tierForStatus(past_due) == pro), so no SetManaged happens.
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	var changed []string
	applier := NewApplier(store, pw, nil, nil).WithPlanChanged(func(handle string) { changed = append(changed, handle) })

	event := mustEvent("evt_invoice_paid_2", stripe.EventTypeInvoicePaid,
		`{"customer":"cus_inv","id":"in_4","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_70"}}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	sub, err := store.Subscription(ctx, "sub_70")
	if err != nil || sub == nil || !sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription after invoice.paid = %+v, %v; want grace cleared", sub, err)
	}
	if len(pw.setCalls) != 0 {
		t.Fatalf("SetManaged calls = %+v; want none (row already correct)", pw.setCalls)
	}
	if len(changed) != 1 || changed[0] != "acme" {
		t.Fatalf("plan-changed calls = %v; want exactly [acme] despite the skipped write", changed)
	}
}

// Billing rows are keyed by the namespace string and freed handles can be
// claimed again, so an event is applied only when it is billed to the
// namespace's CURRENT customer. A subscription that names acme in its
// metadata but belongs to another (or no recorded) customer is a previous
// owner's: it is dropped as handled, and acme's rows and plan stay put.
func TestApplyDropsEventsForCustomersTheNamespaceDoesNotOwn(t *testing.T) {
	subBody := func(status string) string {
		return `{"id":"sub_old","customer":"cus_old","status":"` + status + `","metadata":{"namespace":"acme"},` +
			`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`
	}
	for _, tc := range []struct {
		name    string
		current string // acme's recorded customer, "" for none
		event   stripe.Event
	}{
		{"late subscription.deleted, new owner has a customer", "cus_new",
			mustEvent("evt_1", stripe.EventTypeCustomerSubscriptionDeleted, subBody("canceled"))},
		{"subscription.updated, no customer recorded", "",
			mustEvent("evt_2", stripe.EventTypeCustomerSubscriptionUpdated, subBody("active"))},
		{"checkout.session.completed for another customer", "cus_new",
			mustEvent("evt_3", stripe.EventTypeCheckoutSessionCompleted,
				`{"id":"cs_old","client_reference_id":"acme","customer":"cus_old","subscription":"sub_old"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := NewStore(dbtest.Open(t))
			if tc.current != "" {
				ownCustomer(t, store, "acme", tc.current)
			}
			pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
			fetched := &stripe.Subscription{ID: "sub_old", Status: stripe.SubscriptionStatusActive}
			applier := NewApplier(store, pw, nil, fakeFetcher(fetched, nil))

			if err := applier.Apply(ctx, tc.event); err != nil {
				t.Fatalf("Apply: %v; want the event handled (no Stripe retry)", err)
			}
			if sub, _ := store.Subscription(ctx, "sub_old"); sub != nil {
				t.Errorf("subscription row written for an unowned customer: %+v", sub)
			}
			if len(pw.setCalls) != 0 {
				t.Errorf("plan written for an unowned customer: %+v", pw.setCalls)
			}
			got := ""
			if cust, _ := store.CustomerByNamespace(ctx, "acme"); cust != nil {
				got = cust.StripeCustomerID
			}
			if got != tc.current {
				t.Errorf("acme's customer = %q; want %q untouched", got, tc.current)
			}
		})
	}
}

// A still-billing subscription row left over from a previous owner cannot
// move the current owner's plan through its invoices either.
func TestApplyInvoicePaidForUnownedSubscriptionIsDropped(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_new")
	if err := store.UpsertSubscription(ctx, Subscription{ID: "sub_old", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierFree, managedBy: plans.ManagedStripe}}}
	applier := NewApplier(store, pw, nil, nil)
	event := mustEvent("evt_inv_old", stripe.EventTypeInvoicePaid,
		`{"customer":"cus_old","id":"in_old","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_old"}}}`)
	if err := applier.Apply(ctx, event); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierFree || len(pw.setCalls) != 0 {
		t.Errorf("plan row = %+v (writes %+v); want free untouched", row, pw.setCalls)
	}
}

// subEvent is a subscription event for acme billed to cus_acme (liveSub's
// customer for acme).
func subEvent(id string, typ stripe.EventType, subID, status string) stripe.Event {
	return mustEvent(id, typ, `{"id":"`+subID+`","customer":"cus_acme","status":"`+status+`","metadata":{"namespace":"acme"},`+
		`"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)
}

// The tier comes from every subscription the namespace's current customer
// has, never from the one an event happens to be about. The restart flow is
// the case that matters: cancel sub A, subscribe again as sub B, and then a
// late event for A, or a reconcile fix for A, must not write free over B.
func TestPlanTierDerivesFromAllSubscriptions(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_acme")
	pw := &fakePlanWriter{}
	applier := NewApplier(store, pw, nil, nil)
	apply := func(e stripe.Event) {
		t.Helper()
		if err := applier.Apply(ctx, e); err != nil {
			t.Fatalf("Apply %s: %v", e.ID, err)
		}
	}
	wantTier := func(label string, want plans.Tier) {
		t.Helper()
		if got := pw.rows["acme"].tier; got != want {
			t.Fatalf("%s: plan = %q; want %q", label, got, want)
		}
	}

	apply(subEvent("evt_a_created", stripe.EventTypeCustomerSubscriptionCreated, "sub_a", "active"))
	apply(subEvent("evt_a_deleted", stripe.EventTypeCustomerSubscriptionDeleted, "sub_a", "canceled"))
	wantTier("A canceled", plans.TierFree)
	apply(subEvent("evt_b_created", stripe.EventTypeCustomerSubscriptionCreated, "sub_b", "active"))
	wantTier("B active", plans.TierPro)

	// Late events for A, in both shapes: a redelivered deleted, and a stale
	// updated(active) snapshot (dropped by the terminal guard).
	apply(subEvent("evt_a_deleted_late", stripe.EventTypeCustomerSubscriptionDeleted, "sub_a", "canceled"))
	apply(subEvent("evt_a_updated_late", stripe.EventTypeCustomerSubscriptionUpdated, "sub_a", "active"))
	wantTier("late events for A", plans.TierPro)

	// A reconcile fix for A (its local row drifted from Stripe's).
	report, err := NewReconciler(store, pw, applier, fetcherFor(map[string]*stripe.Subscription{
		"sub_a": liveSub("sub_a", "acme", "canceled", "price_pro_annual", 1),
		"sub_b": liveSub("sub_b", "acme", "active", "price_pro_monthly", 1),
	})).Run(ctx, true)
	if err != nil || report.Fixed == 0 {
		t.Fatalf("reconcile = %+v, %v; want A's drift fixed", report, err)
	}
	wantTier("reconcile fix for A", plans.TierPro)

	// Grace and the billing pages read the live subscription, not the dead
	// one the late events just touched.
	if cur, _ := store.SubscriptionByNamespace(ctx, "acme"); cur == nil || cur.ID != "sub_b" {
		t.Errorf("SubscriptionByNamespace = %+v; want the live sub_b", cur)
	}

	// Only when B ends too does the namespace go free.
	apply(subEvent("evt_b_deleted", stripe.EventTypeCustomerSubscriptionDeleted, "sub_b", "canceled"))
	wantTier("B canceled", plans.TierFree)
}

// Any live subscription keeps the namespace on pro, and a live
// subscription billed to a customer the namespace no longer has does not.
func TestNamespaceTier(t *testing.T) {
	for _, tc := range []struct {
		name string
		subs []Subscription
		want plans.Tier
	}{
		{"two live, one canceled", []Subscription{
			{ID: "s1", Status: "active", CustomerID: "cus_1"},
			{ID: "s2", Status: "past_due", CustomerID: "cus_1"},
			{ID: "s3", Status: "canceled", CustomerID: "cus_1"},
		}, plans.TierPro},
		{"all ended", []Subscription{
			{ID: "s1", Status: "canceled", CustomerID: "cus_1"},
			{ID: "s2", Status: "incomplete_expired", CustomerID: "cus_1"},
		}, plans.TierFree},
		{"live row of another customer", []Subscription{
			{ID: "s1", Status: "active", CustomerID: "cus_old"},
			{ID: "s2", Status: "canceled", CustomerID: "cus_1"},
		}, plans.TierFree},
		{"legacy row with no recorded customer", []Subscription{
			{ID: "s1", Status: "trialing"},
		}, plans.TierPro},
		{"past_due inside its grace window", []Subscription{
			{ID: "s1", Status: "past_due", CustomerID: "cus_1", GraceUntil: time.Now().Add(time.Hour)},
		}, plans.TierPro},
		{"past_due past its grace window", []Subscription{
			{ID: "s1", Status: "past_due", CustomerID: "cus_1", GraceUntil: time.Now().Add(-time.Hour)},
		}, plans.TierFree},
		{"expired grace plus an active sibling", []Subscription{
			{ID: "s1", Status: "unpaid", CustomerID: "cus_1", GraceUntil: time.Now().Add(-time.Hour)},
			{ID: "s2", Status: "active", CustomerID: "cus_1"},
		}, plans.TierPro},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := NewStore(dbtest.Open(t))
			ownCustomer(t, store, "acme", "cus_1")
			for _, sub := range tc.subs {
				sub.Namespace, sub.PriceID, sub.Quantity = "acme", "price_pro_monthly", 1
				if err := store.UpsertSubscription(ctx, sub); err != nil {
					t.Fatal(err)
				}
				if !sub.GraceUntil.IsZero() {
					if err := store.SetGrace(ctx, sub.ID, sub.GraceUntil); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := NewApplier(store, &fakePlanWriter{}, nil, nil).namespaceTier(ctx, "acme")
			if err != nil || got != tc.want {
				t.Errorf("namespaceTier = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// An expired grace window keeps the subscription out of the pro-granting set
// until a payment clears it: after the grace sweeper demotes a namespace, a
// later update for the same subscription (past_due -> unpaid, both
// pro-granting statuses) cannot bring pro back, and invoice.paid does.
func TestExpiredGraceStaysExcludedUntilPaid(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	ownCustomer(t, store, "acme", "cus_acme")
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierFree, managedBy: plans.ManagedStripe}}}
	applier := NewApplier(store, pw, nil, nil)
	if err := store.UpsertSubscription(ctx, Subscription{ID: "sub_a", Namespace: "acme", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1, CustomerID: "cus_acme"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGrace(ctx, "sub_a", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	if err := applier.Apply(ctx, subEvent("evt_unpaid", stripe.EventTypeCustomerSubscriptionUpdated, "sub_a", "unpaid")); err != nil {
		t.Fatal(err)
	}
	if got := pw.rows["acme"].tier; got != plans.TierFree {
		t.Fatalf("plan after past_due -> unpaid = %q; want free (grace ran out)", got)
	}

	paid := mustEvent("evt_paid", stripe.EventTypeInvoicePaid,
		`{"customer":"cus_acme","id":"in_1","parent":{"type":"subscription_details","subscription_details":{"subscription":"sub_a"}}}`)
	if err := applier.Apply(ctx, paid); err != nil {
		t.Fatal(err)
	}
	if got := pw.rows["acme"].tier; got != plans.TierPro {
		t.Fatalf("plan after invoice.paid = %q; want pro", got)
	}
}
