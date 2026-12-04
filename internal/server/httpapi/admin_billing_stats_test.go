package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/billing"
)

func TestAdminBillingFactsCountsPayingAndPastDue(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx := context.Background()

	// acme: stripe-managed pro, no grace -- counts as paying, not past due.
	if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged acme: %v", err)
	}
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_acme", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1,
	}); err != nil {
		t.Fatalf("UpsertSubscription acme: %v", err)
	}

	// alice: stripe-managed pro but in a grace window -- counts as both
	// paying and past due, with a grace-ends line.
	if err := planStore.SetManaged(ctx, "alice", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged alice: %v", err)
	}
	graceEnds := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_alice", Namespace: "alice", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1,
	}); err != nil {
		t.Fatalf("UpsertSubscription alice: %v", err)
	}
	if err := billingStore.SetGrace(ctx, "sub_alice", graceEnds); err != nil {
		t.Fatalf("SetGrace: %v", err)
	}

	// beta: a manual comp with a leftover subscription row -- never counts
	// as "paying" (managed_by=manual, not stripe). It also carries a grace
	// window left over from before the comp (e.g. a payment failure that
	// predates an admin comping the namespace): since WritePlan's manual
	// guard means Stripe-driven state can never touch beta again, this must
	// not surface in the past-due list either -- otherwise the admin
	// overview would imply beta is at risk of dropping to free, which a
	// manual grant makes impossible.
	if err := planStore.Set(ctx, "beta", plans.TierMax); err != nil {
		t.Fatalf("Set beta: %v", err)
	}
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_beta", Namespace: "beta", Status: "canceled", PriceID: "price_pro_monthly", Quantity: 1,
	}); err != nil {
		t.Fatalf("UpsertSubscription beta: %v", err)
	}
	if err := billingStore.SetGrace(ctx, "sub_beta", time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("SetGrace beta: %v", err)
	}

	// gamma: already demoted by the grace sweeper, which keeps the EXPIRED
	// marker on the row (billing.grantsPro). No longer at risk, so it is
	// not past due either.
	if err := planStore.SetManaged(ctx, "gamma", plans.TierFree, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged gamma: %v", err)
	}
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_gamma", Namespace: "gamma", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1,
	}); err != nil {
		t.Fatalf("UpsertSubscription gamma: %v", err)
	}
	if err := billingStore.SetGrace(ctx, "sub_gamma", time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatalf("SetGrace gamma: %v", err)
	}

	b, err := s.AdminBillingFacts(ctx)
	if err != nil {
		t.Fatalf("AdminBillingFacts: %v", err)
	}
	if b.Paying != 2 {
		t.Errorf("paying = %d; want 2", b.Paying)
	}
	// beta's grace must not count: managed_by=manual excludes it from
	// past-due despite its grace window; gamma's window has already run out,
	// and acme has no grace window.
	want := []adminhealth.PastDue{{Namespace: "alice", GraceEnds: graceEnds}}
	if len(b.PastDue) != 1 || b.PastDue[0].Namespace != want[0].Namespace || !b.PastDue[0].GraceEnds.Equal(graceEnds) {
		t.Errorf("past due = %+v; want %+v", b.PastDue, want)
	}
}

// TestAdminBillingFactsCountsNamespacesNotRows: a namespace that canceled and
// resubscribed has two subscription rows but is one paying namespace, and
// its canceled row's leftover grace marker does not make it past due.
func TestAdminBillingFactsCountsNamespacesNotRows(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx := context.Background()
	if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged acme: %v", err)
	}
	for _, sub := range []billing.Subscription{
		{ID: "sub_acme_old", Namespace: "acme", Status: "canceled", PriceID: "price_pro_monthly", Quantity: 1},
		{ID: "sub_acme_new", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1},
	} {
		if err := billingStore.UpsertSubscription(ctx, sub); err != nil {
			t.Fatalf("UpsertSubscription %s: %v", sub.ID, err)
		}
	}
	if err := billingStore.SetGrace(ctx, "sub_acme_old", time.Now().UTC().Add(72*time.Hour)); err != nil {
		t.Fatalf("SetGrace: %v", err)
	}

	b, err := s.AdminBillingFacts(ctx)
	if err != nil {
		t.Fatalf("AdminBillingFacts: %v", err)
	}
	if b.Paying != 1 {
		t.Errorf("paying = %d; want 1 (two rows, one namespace)", b.Paying)
	}
	if len(b.PastDue) != 0 {
		t.Errorf("past due = %+v; want none (only the canceled row has a grace marker)", b.PastDue)
	}
}

func TestAdminBillingFactsNoSubscriptionsIsEmptyNotNil(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	b, err := s.AdminBillingFacts(context.Background())
	if err != nil || b == nil {
		t.Fatalf("AdminBillingFacts = %+v, %v; want empty facts", b, err)
	}
	if b.Paying != 0 || len(b.PastDue) != 0 {
		t.Errorf("facts = %+v; want 0 paying, none past due", b)
	}
}

// TestAdminBillingFactsOrdersPastDueBySoonestGrace pins the typed facts the
// health roll-up reads: the namespace whose grace ends first leads, so the
// admin banner names the most urgent one.
func TestAdminBillingFactsOrdersPastDueBySoonestGrace(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx := context.Background()
	for _, row := range []struct {
		ns    string
		grace time.Time
	}{
		{"alpha", time.Now().UTC().Add(20 * 24 * time.Hour)},
		{"zeta", time.Now().UTC().Add(3 * 24 * time.Hour)},
	} {
		if err := planStore.SetManaged(ctx, row.ns, plans.TierPro, plans.ManagedStripe); err != nil {
			t.Fatalf("SetManaged %s: %v", row.ns, err)
		}
		if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
			ID: "sub_" + row.ns, Namespace: row.ns, Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1,
		}); err != nil {
			t.Fatalf("UpsertSubscription %s: %v", row.ns, err)
		}
		if err := billingStore.SetGrace(ctx, "sub_"+row.ns, row.grace); err != nil {
			t.Fatalf("SetGrace %s: %v", row.ns, err)
		}
	}

	b, err := s.AdminBillingFacts(ctx)
	if err != nil {
		t.Fatalf("AdminBillingFacts: %v", err)
	}
	if b.Paying != 2 || len(b.PastDue) != 2 {
		t.Fatalf("facts = %+v; want 2 paying, 2 past due", b)
	}
	if b.PastDue[0].Namespace != "zeta" || b.PastDue[1].Namespace != "alpha" {
		t.Errorf("past-due order = %+v; want zeta (grace in 3 days) before alpha (20 days)", b.PastDue)
	}
}

func TestAdminBillingFactsNilWhenBillingUnwired(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	s.billingStore = nil
	if b, err := s.AdminBillingFacts(context.Background()); b != nil || err != nil {
		t.Errorf("AdminBillingFacts = %+v, %v; want nil, nil when billingStore is unwired", b, err)
	}
}
