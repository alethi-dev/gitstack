package billing

import (
	"context"
	"testing"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// seedSub records a local subscription row for ns, and "cus_<ns>" as ns's
// current customer: the ownership the reconciler checks before a fix (see
// customerOwnsNamespace). liveSub bills the same customer.
func seedSub(t *testing.T, store *Store, id, ns, status, price string, qty int) {
	t.Helper()
	if err := store.UpsertCustomer(context.Background(), Customer{Namespace: ns, StripeCustomerID: "cus_" + ns}); err != nil {
		t.Fatalf("seed customer %s: %v", ns, err)
	}
	if err := store.UpsertSubscription(context.Background(), Subscription{
		ID: id, Namespace: ns, Status: status, PriceID: price, Quantity: qty, CustomerID: "cus_" + ns,
	}); err != nil {
		t.Fatalf("seed subscription %s: %v", id, err)
	}
}

func liveSub(id, ns, status, price string, qty int64) *stripe.Subscription {
	return &stripe.Subscription{
		ID:       id,
		Customer: &stripe.Customer{ID: "cus_" + ns},
		Status:   stripe.SubscriptionStatus(status),
		Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{
			Quantity: qty, Price: &stripe.Price{ID: price},
		}}},
	}
}

// fetcherFor returns a SubscriptionFetcher that serves canned subscriptions
// by id, erroring for any id not in the map.
func fetcherFor(subs map[string]*stripe.Subscription) SubscriptionFetcher {
	return func(ctx context.Context, id string) (*stripe.Subscription, error) {
		if s, ok := subs[id]; ok {
			return s, nil
		}
		return nil, errNotFound(id)
	}
}

type notFoundErr string

func (e notFoundErr) Error() string { return "no such subscription: " + string(e) }
func errNotFound(id string) error   { return notFoundErr(id) }

func TestReconcileNoDriftIsANoOp(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_1", "acme", "active", "price_pro_monthly", 3)
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	applier := NewApplier(store, pw, nil, nil)
	rc := NewReconciler(store, pw, applier, fetcherFor(map[string]*stripe.Subscription{
		"sub_1": liveSub("sub_1", "acme", "active", "price_pro_monthly", 3),
	}))

	report, err := rc.Run(ctx, true)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Checked != 1 || len(report.Drift) != 0 || report.Fixed != 0 {
		t.Errorf("report = %+v; want checked=1 no drift fixed=0", report)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("plan write happened despite no drift: %+v", pw.setCalls)
	}
}

func TestReconcileReadOnlyReportsDriftWithoutWriting(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_2", "acme", "active", "price_pro_monthly", 2)
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	applier := NewApplier(store, pw, nil, nil)
	rc := NewReconciler(store, pw, applier, fetcherFor(map[string]*stripe.Subscription{
		"sub_2": liveSub("sub_2", "acme", "past_due", "price_pro_monthly", 4),
	}))

	report, err := rc.Run(ctx, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Fixed != 0 {
		t.Errorf("Fixed = %d; want 0 (fix=false)", report.Fixed)
	}
	fields := map[string]bool{}
	for _, d := range report.Drift {
		fields[d.Field] = true
		if d.Namespace != "acme" || d.Subscription != "sub_2" {
			t.Errorf("drift row = %+v; want namespace=acme subscription=sub_2", d)
		}
	}
	if !fields["status"] || !fields["quantity"] {
		t.Errorf("drift fields = %v; want status and quantity present", fields)
	}
	// Read-only: local row must be untouched.
	sub, err := store.Subscription(ctx, "sub_2")
	if err != nil || sub == nil || sub.Status != "active" || sub.Quantity != 2 {
		t.Errorf("local subscription mutated by a read-only run: %+v, %v", sub, err)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("plan write happened in read-only mode: %+v", pw.setCalls)
	}
}

func TestReconcileFixCorrectsLocalRowAndReassertsPlan(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_3", "acme", "active", "price_pro_monthly", 2)
	// Local plan is stale free/stripe (e.g. a missed webhook); Stripe says
	// the subscription is live and should grant pro.
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierFree, managedBy: plans.ManagedStripe}}}
	auditFn, calls := newAuditRecorder()
	applier := NewApplier(store, pw, auditFn, nil)
	rc := NewReconciler(store, pw, applier, fetcherFor(map[string]*stripe.Subscription{
		"sub_3": liveSub("sub_3", "acme", "active", "price_pro_annual", 5),
	}))

	report, err := rc.Run(ctx, true)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Fixed != 1 {
		t.Fatalf("Fixed = %d; want 1", report.Fixed)
	}
	sub, err := store.Subscription(ctx, "sub_3")
	if err != nil || sub == nil || sub.PriceID != "price_pro_annual" || sub.Quantity != 5 {
		t.Fatalf("local subscription after fix = %+v, %v; want price_pro_annual/5", sub, err)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierPro || row.managedBy != plans.ManagedStripe {
		t.Errorf("plan row = %+v; want reasserted to pro/stripe", row)
	}
	// The admin_audit actor for a reconcile-driven plan write must read
	// "reconcile", distinct from webhook_apply_test.go's "stripe" assertions
	// (e.g. TestApplyCheckoutSessionCompleted) -- otherwise an admin-triggered
	// `gsadmin billing reconcile --fix` is indistinguishable in the audit
	// trail from a genuine Stripe webhook write.
	if len(*calls) != 1 {
		t.Fatalf("audit calls = %d; want 1", len(*calls))
	}
	if c := (*calls)[0]; c.actor != "reconcile" {
		t.Errorf("audit actor = %q; want %q", c.actor, "reconcile")
	}
}

func TestReconcileManualNamespaceNeverPlanRewritten(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_4", "beta", "canceled", "price_pro_monthly", 1)
	// An admin comp: max/manual. Stripe shows the subscription came back
	// active -- worth flagging, never worth silently overwriting the comp.
	pw := &fakePlanWriter{rows: map[string]planRow{"beta": {tier: plans.TierMax, managedBy: plans.ManagedManual}}}
	applier := NewApplier(store, pw, nil, nil)
	rc := NewReconciler(store, pw, applier, fetcherFor(map[string]*stripe.Subscription{
		"sub_4": liveSub("sub_4", "beta", "active", "price_pro_monthly", 1),
	}))

	report, err := rc.Run(ctx, true)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.ManualConflicts) != 1 || report.ManualConflicts[0].Namespace != "beta" {
		t.Fatalf("ManualConflicts = %+v; want one entry for beta", report.ManualConflicts)
	}
	// The subscription mirror is still corrected for observability...
	sub, err := store.Subscription(ctx, "sub_4")
	if err != nil || sub == nil || sub.Status != "active" {
		t.Fatalf("local subscription = %+v, %v; want status=active (mirror still corrected)", sub, err)
	}
	// ...but the manual plan grant is untouched.
	if row := pw.rows["beta"]; row.tier != plans.TierMax || row.managedBy != plans.ManagedManual {
		t.Errorf("plan row = %+v; want untouched max/manual", row)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("SetManaged called despite manual comp: %+v", pw.setCalls)
	}
}

func TestReconcileFetchErrorSkipsSubscriptionWithoutFailingRun(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_5", "acme", "active", "price_pro_monthly", 1)
	seedSub(t, store, "sub_6", "gamma", "active", "price_pro_monthly", 1)
	pw := &fakePlanWriter{
		rows: map[string]planRow{
			"acme":  {tier: plans.TierPro, managedBy: plans.ManagedStripe},
			"gamma": {tier: plans.TierPro, managedBy: plans.ManagedStripe},
		},
	}
	applier := NewApplier(store, pw, nil, nil)
	// sub_5 has no fetch stub -> errors; sub_6 fetches fine and drifts.
	rc := NewReconciler(store, pw, applier, fetcherFor(map[string]*stripe.Subscription{
		"sub_6": liveSub("sub_6", "gamma", "past_due", "price_pro_monthly", 1),
	}))

	report, err := rc.Run(ctx, false)
	if err != nil {
		t.Fatalf("Run: %v; want nil even though one subscription failed to fetch", err)
	}
	if report.Checked != 2 {
		t.Errorf("Checked = %d; want 2 (both rows attempted)", report.Checked)
	}
	if len(report.Drift) != 1 || report.Drift[0].Namespace != "gamma" {
		t.Errorf("Drift = %+v; want exactly gamma's status drift", report.Drift)
	}
}

// WithSkipTerminal (the periodic job) never asks Stripe about a canceled or
// incomplete_expired row: Stripe never reactivates one, so the fetch would
// only spend API budget, and an old ended subscription must not re-assert
// free over a namespace that has since subscribed again. Live rows are
// still checked and fixed.
func TestReconcileSkipTerminal(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_old", "acme", "canceled", "price_pro_monthly", 1)
	seedSub(t, store, "sub_exp", "acme", "incomplete_expired", "price_pro_monthly", 1)
	seedSub(t, store, "sub_new", "acme", "past_due", "price_pro_monthly", 1)
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	var fetched []string
	fetch := func(ctx context.Context, id string) (*stripe.Subscription, error) {
		fetched = append(fetched, id)
		return liveSub(id, "acme", "active", "price_pro_monthly", 1), nil
	}
	rc := NewReconciler(store, pw, NewApplier(store, pw, nil, nil), fetch).WithSkipTerminal()

	report, err := rc.Run(ctx, true)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fetched) != 1 || fetched[0] != "sub_new" {
		t.Fatalf("fetched = %v; want only the live sub_new", fetched)
	}
	if report.Checked != 1 || report.Fixed != 1 {
		t.Errorf("report = %+v; want checked=1 fixed=1", report)
	}
	if sub, _ := store.Subscription(ctx, "sub_new"); sub == nil || sub.Status != "active" {
		t.Errorf("sub_new = %+v; want active after fix", sub)
	}
	if row := pw.rows["acme"]; row.tier != plans.TierPro {
		t.Errorf("plan row = %+v; want pro (the canceled row must not demote it)", row)
	}
}

// The reconciler applies the webhook's ownership rule before a fix: a row
// whose live subscription bills a customer other than the namespace's
// current one (a previous owner of the handle) is reported as drift but
// never rewrites the current owner's row or plan.
func TestReconcileSkipsFixForUnownedSubscription(t *testing.T) {
	ctx := context.Background()
	store := NewStore(dbtest.Open(t))
	seedSub(t, store, "sub_old", "acme", "active", "price_pro_monthly", 1)
	pw := &fakePlanWriter{rows: map[string]planRow{"acme": {tier: plans.TierPro, managedBy: plans.ManagedStripe}}}
	live := liveSub("sub_old", "someone-else", "canceled", "price_pro_monthly", 1)
	rc := NewReconciler(store, pw, NewApplier(store, pw, nil, nil), fetcherFor(map[string]*stripe.Subscription{"sub_old": live}))

	report, err := rc.Run(ctx, true)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Drift) == 0 || report.Fixed != 0 {
		t.Errorf("report = %+v; want drift reported, nothing fixed", report)
	}
	if sub, _ := store.Subscription(ctx, "sub_old"); sub == nil || sub.Status != "active" {
		t.Errorf("row = %+v; want untouched", sub)
	}
	if len(pw.setCalls) != 0 {
		t.Errorf("plan written for an unowned subscription: %+v", pw.setCalls)
	}
}
