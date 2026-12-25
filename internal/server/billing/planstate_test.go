package billing_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// TestResolverOverTheStore resolves namespaces of every shape through one
// PlanState read, with grace and without: a user and an org on pro, a
// running and an expired grace window, a window on another customer's
// subscription, a user with no plan row and a namespace that is no one's.
func TestResolverOverTheStore(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	for _, u := range [][2]string{{"U1", "ann"}, {"U2", "beta"}, {"U3", "gamma"}, {"U4", "solo"}} {
		if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ($1, $2)`, u[0], u[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.NewOrgNamespacePostgresStore(sqlDB).Add(ctx, registry.OrgNamespace{Handle: "acme", CreatedByULID: "U1", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	planStore := plans.New(sqlDB)
	store := billing.NewStore(sqlDB)
	for _, ns := range []string{"ann", "acme", "beta", "gamma"} {
		if err := planStore.Set(ctx, ns, plans.TierPro); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	acmeGrace := now.Add(time.Hour).UTC().Truncate(time.Second)
	for _, c := range []struct {
		ns, sub, customer, subCustomer string
		grace                          time.Time
	}{
		{"acme", "sub_acme", "cus_acme", "cus_acme", acmeGrace},
		{"beta", "sub_beta", "cus_beta", "", now.Add(-time.Hour)},
		{"gamma", "sub_gamma", "cus_gamma", "cus_other", now.Add(time.Hour)},
	} {
		if err := store.UpsertCustomer(ctx, billing.Customer{Namespace: c.ns, StripeCustomerID: c.customer}); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertSubscription(ctx, billing.Subscription{ID: c.sub, Namespace: c.ns, Status: "past_due",
			PriceID: "price_pro_monthly", Quantity: 1, CustomerID: c.subCustomer}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetGrace(ctx, c.sub, c.grace); err != nil {
			t.Fatal(err)
		}
	}
	type want struct {
		tier    plans.Tier
		inGrace bool
	}
	for _, grace := range []bool{true, false} {
		r := billing.NewResolver(store, grace)
		betaTier := plans.TierPro
		if grace {
			betaTier = plans.TierFree
		}
		for ns, w := range map[string]want{
			"ann": {plans.TierPro, false},
			// acme alone is in grace; beta's window (on a row with no
			// recorded customer, which counts as its own) has run out;
			// gamma's is on another customer's subscription.
			"acme":   {plans.TierPro, grace},
			"beta":   {betaTier, false},
			"gamma":  {plans.TierPro, false},
			"solo":   {plans.TierFree, false},
			"nobody": {plans.TierFree, false},
		} {
			cctx, totals := tally.With(ctx)
			got := r.Effective(cctx, ns)
			if got.Tier != w.tier || got.InGrace != w.inGrace || got.TierUnknown || got.Ent != plans.For(w.tier) {
				t.Errorf("grace=%v %s: %+v; want tier %s, in grace %v", grace, ns, got, w.tier, w.inGrace)
			}
			if w.inGrace && !got.GraceEnds.Equal(acmeGrace) {
				t.Errorf("grace=%v %s: GraceEnds %v; want %v", grace, ns, got.GraceEnds, acmeGrace)
			}
			if n := totals.Count(tally.Postgres); n != 1 {
				t.Errorf("grace=%v %s: %d queries, want 1", grace, ns, n)
			}
		}
	}
}
