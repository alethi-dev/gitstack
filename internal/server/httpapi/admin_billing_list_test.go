package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestAdminBillingList: the paying namespaces with their seats, status
// and Stripe link, the past-due one among them with its grace end, and
// the comps; a Stripe row demoted to free and a manual freeze are in no
// list, and the paying list is exactly what AdminBillingFacts counts.
func TestAdminBillingList(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx := context.Background()
	q := db.New(s.sqlDB)
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: "01J000000000000000000000B0", Handle: "bob", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "labs", CreatedByULID: ulidAlice, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	members := registry.NewOrgMemberPostgresStore(s.sqlDB)
	s.WithOrgMembers(members)
	for _, u := range []string{ulidAlice, "01J000000000000000000000B0"} {
		if err := members.SeedOwner(ctx, "acme", u, "t"); err != nil {
			t.Fatal(err)
		}
	}

	setPlan := func(ns string, tier plans.Tier, managedBy string) {
		t.Helper()
		if err := planStore.SetManaged(ctx, ns, tier, managedBy); err != nil {
			t.Fatal(err)
		}
	}
	addSub := func(sub billing.Subscription) {
		t.Helper()
		if err := billingStore.UpsertSubscription(ctx, sub); err != nil {
			t.Fatal(err)
		}
	}
	// acme: an org paying for 5 seats, 2 used, with a Stripe customer.
	periodEnd := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	setPlan("acme", plans.TierPro, plans.ManagedStripe)
	addSub(billing.Subscription{ID: "sub_acme", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 5, CurrentPeriodEnd: periodEnd})
	if err := billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_acme"}); err != nil {
		t.Fatal(err)
	}
	// alice: personal, past due, grace running.
	graceEnds := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	setPlan("alice", plans.TierPro, plans.ManagedStripe)
	addSub(billing.Subscription{ID: "sub_alice", Namespace: "alice", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1})
	if err := billingStore.SetGrace(ctx, "sub_alice", graceEnds); err != nil {
		t.Fatal(err)
	}
	// gamma: demoted to free by the sweeper; not paying.
	setPlan("gamma", plans.TierFree, plans.ManagedStripe)
	addSub(billing.Subscription{ID: "sub_gamma", Namespace: "gamma", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1})
	// Comps: bob (a user) and labs (an org); frozen is a manual free row.
	setPlan("bob", plans.TierPro, plans.ManagedManual)
	setPlan("labs", plans.TierMax, plans.ManagedManual)
	setPlan("frozen", plans.TierFree, plans.ManagedManual)

	list, err := s.AdminBillingList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Paying) != 2 || list.Paying[0].Namespace != "acme" || list.Paying[1].Namespace != "alice" {
		t.Fatalf("paying = %+v; want acme, alice", list.Paying)
	}
	acme := list.Paying[0]
	if !acme.PeriodEnd.Equal(periodEnd) {
		t.Errorf("acme period end = %v; want %v", acme.PeriodEnd, periodEnd)
	}
	acme.PeriodEnd = time.Time{}
	wantAcme := adminstate.PayingNamespace{
		Namespace: "acme", Org: true, Tier: "pro", Status: "active", SeatsUsed: 2, Seats: 5,
		StripeURL: "https://dashboard.stripe.com/test/customers/cus_acme",
	}
	if acme != wantAcme {
		t.Errorf("acme = %+v; want %+v", acme, wantAcme)
	}
	alice := list.Paying[1]
	if alice.Org || alice.SeatsUsed != 1 || alice.Seats != 1 || alice.Status != "past_due" || !alice.GraceEnds.Equal(graceEnds) || alice.StripeURL != "" {
		t.Errorf("alice = %+v; want personal, 1 of 1 seats, past_due until %v, no Stripe link", alice, graceEnds)
	}
	if len(list.PastDue) != 1 || list.PastDue[0].Namespace != "alice" || !list.PastDue[0].GraceEnds.Equal(graceEnds) {
		t.Errorf("past due = %+v; want alice", list.PastDue)
	}
	wantComped := []adminstate.CompedNamespace{{Namespace: "bob", Tier: "pro"}, {Namespace: "labs", Org: true, Tier: "max"}}
	if len(list.Comped) != len(wantComped) || list.Comped[0] != wantComped[0] || list.Comped[1] != wantComped[1] {
		t.Errorf("comped = %+v; want %+v", list.Comped, wantComped)
	}

	facts, err := s.AdminBillingFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Paying != len(list.Paying) || len(facts.PastDue) != len(list.PastDue) {
		t.Errorf("facts = %+v; want the list's counts (%d paying, %d past due)", facts, len(list.Paying), len(list.PastDue))
	}
}

func TestAdminBillingListEmptyAndUnwired(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	list, err := s.AdminBillingList(context.Background())
	if err != nil || list == nil || len(list.Paying)+len(list.PastDue)+len(list.Comped) != 0 {
		t.Errorf("AdminBillingList = %+v, %v; want an empty list", list, err)
	}
	s.billingStore = nil
	if list, err := s.AdminBillingList(context.Background()); list != nil || err != nil {
		t.Errorf("AdminBillingList = %+v, %v; want nil, nil when billingStore is unwired", list, err)
	}
}
