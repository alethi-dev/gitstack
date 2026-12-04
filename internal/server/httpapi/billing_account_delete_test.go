package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Deleting an account cancels its personal namespace's live Stripe
// subscriptions first. A failed cancel aborts the deletion (the account
// stays, so the admin can retry) rather than orphaning a subscription that
// keeps billing with nothing here left to cancel it.
// Ended subscriptions are not sent to Stripe, and a server without billing
// deletes as before.
func TestUserDeleteCancelsStripeSubscriptions(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/admin/users/bob"
	for _, tc := range []struct {
		name         string
		billingOn    bool
		cancelErr    error
		wantStatus   int
		wantCanceled []string
		wantDeleted  bool
	}{
		{
			name: "live subscription canceled", billingOn: true,
			wantStatus: http.StatusOK, wantCanceled: []string{"sub_live"}, wantDeleted: true,
		},
		{
			name: "cancel failure aborts the delete", billingOn: true, cancelErr: errors.New("stripe down"),
			wantStatus: http.StatusBadGateway, wantCanceled: []string{"sub_live"}, wantDeleted: false,
		},
		{
			name:       "billing disabled skips cleanly",
			wantStatus: http.StatusOK, wantDeleted: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), bobUser()}, nil)
			ctx := context.Background()
			store := billing.NewStore(srv.sqlDB)
			srv.WithBillingStore(store)
			if tc.billingOn {
				srv.WithBilling(billing.NewClient(config.StripeConfig{SecretKey: "sk_test_fake"}))
			}
			for _, sub := range []billing.Subscription{
				{ID: "sub_live", Namespace: "bob", Status: "active", PriceID: "price_pro_monthly", Quantity: 1},
				{ID: "sub_old", Namespace: "bob", Status: "canceled", PriceID: "price_pro_monthly", Quantity: 1},
				{ID: "sub_other", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1},
			} {
				if err := store.UpsertSubscription(ctx, sub); err != nil {
					t.Fatalf("seed %s: %v", sub.ID, err)
				}
			}
			var canceled []string
			srv.billingSubscriptionCancel = func(_ context.Context, id string) error {
				canceled = append(canceled, id)
				return tc.cancelErr
			}

			res := doAuthReq(t, ts, http.MethodDelete, path, "", adminToken)
			defer res.Body.Close()
			if res.StatusCode != tc.wantStatus {
				t.Fatalf("delete = %d; want %d", res.StatusCode, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusBadGateway {
				if code := errCode(t, res); code != "billing_cancel_failed" {
					t.Errorf("code = %q; want billing_cancel_failed", code)
				}
			}
			if fmt.Sprint(canceled) != fmt.Sprint(tc.wantCanceled) {
				t.Errorf("canceled = %v; want %v", canceled, tc.wantCanceled)
			}
			if _, ok := srv.users.ByHandle(ctx, "bob"); ok == tc.wantDeleted {
				t.Errorf("bob present = %v; want deleted = %v", ok, tc.wantDeleted)
			}
			// A deleted account's billing records are forgotten (a later
			// claimant of the handle must not inherit them); another
			// namespace's are untouched; an aborted delete keeps them.
			bobSubs, _ := store.SubscriptionsByNamespace(ctx, "bob")
			if gone := len(bobSubs) == 0; gone != tc.wantDeleted {
				t.Errorf("bob's subscription rows gone = %v; want %v (%+v)", gone, tc.wantDeleted, bobSubs)
			}
			if other, _ := store.Subscription(ctx, "sub_other"); other == nil {
				t.Error("another namespace's subscription row was removed")
			}
		})
	}
}

// A recreated account must not inherit the deleted account's Stripe billing:
// deletion forgets the local customer, subscription and checkout-session
// records (billing rows are keyed by the handle string, and handles can be
// claimed again), and the webhook only applies events billed to the
// namespace's current customer. So after deleting bob and signing up a new
// bob: the portal has no customer to open, checkout mints a fresh customer
// rather than reusing the old one, and a late event for the old
// subscription is dropped without touching the new owner's plan.
func TestRecreatedAccountDoesNotInheritBilling(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), bobUser()}, nil)
	ctx := context.Background()
	srv.plans = plans.New(srv.sqlDB)
	store := billing.NewStore(srv.sqlDB)
	srv.WithBilling(billing.NewClient(config.StripeConfig{SecretKey: "sk_test_fake"}))
	srv.WithBillingStore(store)
	srv.WithBillingApplier(billing.NewApplier(store, srv.plans, nil, nil))
	var canceled, expired []string
	srv.billingSubscriptionCancel = func(_ context.Context, id string) error { canceled = append(canceled, id); return nil }
	srv.billingCheckoutExpire = func(_ context.Context, id string) error { expired = append(expired, id); return nil }

	// The old bob paid: customer, live subscription, Pro, and an open
	// checkout session from a second tab.
	if err := store.UpsertCustomer(ctx, billing.Customer{Namespace: "bob", StripeCustomerID: "cus_old"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertSubscription(ctx, billing.Subscription{ID: "sub_old", Namespace: "bob", Status: "active", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SwapCheckoutSession(ctx, "bob", "cs_old"); err != nil {
		t.Fatal(err)
	}
	if err := srv.plans.SetManaged(ctx, "bob", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatal(err)
	}

	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d; want 200", res.StatusCode)
	}
	if fmt.Sprint(canceled) != "[sub_old]" || fmt.Sprint(expired) != "[cs_old]" {
		t.Fatalf("canceled %v, expired %v; want [sub_old], [cs_old]", canceled, expired)
	}

	// A new account claims the freed handle.
	if err := srv.users.Add(ctx, bobUser()); err != nil {
		t.Fatalf("recreate bob: %v", err)
	}

	if _, err := srv.StartPortal(ctx, "bob", "https://example/return"); !errors.Is(err, billing.ErrNoBillingCustomer) {
		t.Errorf("portal for the new bob: err = %v; want ErrNoBillingCustomer", err)
	}

	api := &fakeCheckoutAPI{}
	if _, err := srv.startCheckoutWith(ctx, api, "bob", "ulid-new-bob", "newbob@example.com", "monthly", 1); err != nil {
		t.Fatalf("checkout for the new bob: %v", err)
	}
	if cust, _ := store.CustomerByNamespace(ctx, "bob"); cust == nil || cust.StripeCustomerID != "cus_1" {
		t.Fatalf("new bob's customer = %+v; want the freshly created cus_1, not cus_old", cust)
	}
	if len(expired) != 1 {
		t.Errorf("checkout expired %v; the deleted account's session must not be superseded again", expired)
	}

	// The new owner pays; then a late event for the old subscription lands.
	if err := srv.plans.SetManaged(ctx, "bob", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatal(err)
	}
	late := stripe.Event{
		ID:   "evt_late_old",
		Type: stripe.EventTypeCustomerSubscriptionDeleted,
		Data: &stripe.EventData{Raw: json.RawMessage(`{"id":"sub_old","customer":"cus_old","status":"canceled",` +
			`"metadata":{"namespace":"bob"},"items":{"data":[{"quantity":1,"price":{"id":"price_pro_monthly"}}]}}`)},
	}
	if err := srv.billingApplier.Apply(ctx, late); err != nil {
		t.Fatalf("late event: %v; want it dropped as handled", err)
	}
	if tier, _ := srv.plans.Tier(ctx, "bob"); tier != plans.TierPro {
		t.Errorf("new bob's plan = %q after the old subscription's late event; want pro untouched", tier)
	}
	if sub, _ := store.Subscription(ctx, "sub_old"); sub != nil {
		t.Errorf("old subscription row came back: %+v", sub)
	}
}
