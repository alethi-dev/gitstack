package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// TestUpdateSubscriptionQuantityNilClientFailsClosed matches this package's
// other nil-*Client tests (client_test.go): a Server field left unwired
// (billing disabled, no Stripe secret key) must never panic, only error.
func TestUpdateSubscriptionQuantityNilClientFailsClosed(t *testing.T) {
	var c *Client
	if err := c.UpdateSubscriptionQuantity(context.Background(), "sub_123", 3); err == nil {
		t.Error("UpdateSubscriptionQuantity on nil *Client = nil error; want an error")
	}
}

// TestUpdateSubscriptionQuantityDisabledClientFailsClosed covers a
// constructed-but-disabled Client (no secret key) the same way -- Enabled()
// false must mean no Stripe call is ever attempted.
func TestUpdateSubscriptionQuantityDisabledClientFailsClosed(t *testing.T) {
	c := NewClient(config.StripeConfig{})
	if err := c.UpdateSubscriptionQuantity(context.Background(), "sub_123", 3); err == nil {
		t.Error("UpdateSubscriptionQuantity on disabled Client = nil error; want an error")
	}
}

// TestSubscriptionItemID covers subscriptionItemID's three shapes: nil
// Items, empty Items.Data, and a populated Items.Data -- matching
// TestCheckoutSessionParams's shape in this same package.
func TestSubscriptionItemID(t *testing.T) {
	tests := []struct {
		name    string
		sub     *stripe.Subscription
		want    string
		wantErr bool
	}{
		{
			name:    "nil items",
			sub:     &stripe.Subscription{ID: "sub_nil"},
			wantErr: true,
		},
		{
			name:    "empty items data",
			sub:     &stripe.Subscription{ID: "sub_empty", Items: &stripe.SubscriptionItemList{Data: nil}},
			wantErr: true,
		},
		{
			name: "populated items data",
			sub: &stripe.Subscription{
				ID: "sub_full",
				Items: &stripe.SubscriptionItemList{
					Data: []*stripe.SubscriptionItem{{ID: "si_first"}, {ID: "si_second"}},
				},
			},
			want: "si_first",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := subscriptionItemID(tt.sub)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("subscriptionItemID(%s) = %q, nil; want an error", tt.name, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("subscriptionItemID(%s) = %q, %v; want no error", tt.name, got, err)
			}
			if got != tt.want {
				t.Errorf("subscriptionItemID(%s) = %q; want %q", tt.name, got, tt.want)
			}
		})
	}
}

func TestCancelSubscriptionDisabled(t *testing.T) {
	c := NewClient(config.StripeConfig{})
	if err := c.CancelSubscription(context.Background(), "sub_1"); !errors.Is(err, ErrBillingDisabled) {
		t.Fatalf("err = %v; want ErrBillingDisabled", err)
	}
}
