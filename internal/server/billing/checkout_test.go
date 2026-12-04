package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// Real Stripe test-mode round-trips (an actual CreateCheckoutSession/
// EnsureCustomer call reaching the Stripe API) are manual QA, not covered
// here: the SDK's Backend is not fakeable from this package without a test
// double the codebase does not yet have. These tests cover everything that
// runs before the network call -- params construction and the disabled/
// unconfigured error paths -- which is where the real bugs would be.

func TestCreateCheckoutSessionDisabled(t *testing.T) {
	c := NewClient(config.StripeConfig{}) // no secret key -> disabled
	_, err := c.CreateCheckoutSession(context.Background(), CheckoutParams{
		Namespace: "acme", Interval: "monthly", Quantity: 1,
	})
	if !errors.Is(err, ErrBillingDisabled) {
		t.Fatalf("err = %v; want ErrBillingDisabled", err)
	}
}

func TestCreateCheckoutSessionPriceNotConfigured(t *testing.T) {
	c := NewClient(config.StripeConfig{SecretKey: "sk_test_123"}) // no prices configured
	_, err := c.CreateCheckoutSession(context.Background(), CheckoutParams{
		Namespace: "acme", Interval: "monthly", Quantity: 1,
	})
	if !errors.Is(err, ErrPriceNotConfigured) {
		t.Fatalf("err = %v; want ErrPriceNotConfigured", err)
	}
}

func TestCreateCheckoutSessionBadInterval(t *testing.T) {
	c := NewClient(config.StripeConfig{
		SecretKey: "sk_test_123", PriceProMonthly: "price_m", PriceProAnnual: "price_a",
	})
	_, err := c.CreateCheckoutSession(context.Background(), CheckoutParams{
		Namespace: "acme", Interval: "quarterly", Quantity: 1,
	})
	if !errors.Is(err, ErrPriceNotConfigured) {
		t.Fatalf("err = %v; want ErrPriceNotConfigured", err)
	}
}

func TestEnsureCustomerDisabled(t *testing.T) {
	c := NewClient(config.StripeConfig{})
	_, err := c.EnsureCustomer(context.Background(), "acme", "a@example.com")
	if !errors.Is(err, ErrBillingDisabled) {
		t.Fatalf("err = %v; want ErrBillingDisabled", err)
	}
}

func TestExpireCheckoutSessionDisabled(t *testing.T) {
	c := NewClient(config.StripeConfig{})
	if err := c.ExpireCheckoutSession(context.Background(), "cs_1"); !errors.Is(err, ErrBillingDisabled) {
		t.Fatalf("err = %v; want ErrBillingDisabled", err)
	}
}

// expireOutcome decides what a refused expire means from the session's real
// status: already expired is fine (nothing left to pay), already complete is
// ErrCheckoutSessionCompleted (the namespace just paid), and a session that
// is somehow still open keeps the original error so the caller refuses.
func TestExpireOutcome(t *testing.T) {
	expireErr := errors.New("stripe: not expirable")
	for _, tc := range []struct {
		status stripe.CheckoutSessionStatus
		want   error
	}{
		{stripe.CheckoutSessionStatusExpired, nil},
		{stripe.CheckoutSessionStatusComplete, ErrCheckoutSessionCompleted},
		{stripe.CheckoutSessionStatusOpen, expireErr},
	} {
		got := expireOutcome("cs_1", tc.status, expireErr)
		if (tc.want == nil) != (got == nil) || !errors.Is(got, tc.want) {
			t.Errorf("expireOutcome(%s) = %v; want %v", tc.status, got, tc.want)
		}
	}
}

func TestCheckoutSessionParams(t *testing.T) {
	p := CheckoutParams{
		Namespace:     "acme",
		CustomerEmail: "a@example.com",
		Interval:      "monthly",
		Quantity:      3,
		SuccessURL:    "https://gitstack.sh/buy/success?ns=acme",
		CancelURL:     "https://gitstack.sh/buy?canceled=1",
	}
	params := checkoutSessionParams(p, "price_123")

	if got := stripe.StringValue(params.Mode); got != string(stripe.CheckoutSessionModeSubscription) {
		t.Errorf("Mode = %q; want %q", got, stripe.CheckoutSessionModeSubscription)
	}
	if len(params.LineItems) != 1 {
		t.Fatalf("LineItems = %d; want 1", len(params.LineItems))
	}
	if got := stripe.StringValue(params.LineItems[0].Price); got != "price_123" {
		t.Errorf("LineItems[0].Price = %q; want price_123", got)
	}
	if got := stripe.Int64Value(params.LineItems[0].Quantity); got != 3 {
		t.Errorf("LineItems[0].Quantity = %d; want 3", got)
	}
	if got := stripe.StringValue(params.ClientReferenceID); got != "acme" {
		t.Errorf("ClientReferenceID = %q; want acme", got)
	}
	if got := stripe.StringValue(params.SuccessURL); got != p.SuccessURL {
		t.Errorf("SuccessURL = %q; want %q", got, p.SuccessURL)
	}
	if got := stripe.StringValue(params.CancelURL); got != p.CancelURL {
		t.Errorf("CancelURL = %q; want %q", got, p.CancelURL)
	}
	if params.SubscriptionData == nil || params.SubscriptionData.Metadata["namespace"] != "acme" {
		t.Errorf("SubscriptionData.Metadata[namespace] = %+v; want acme", params.SubscriptionData)
	}
	if got := stripe.StringValue(params.CustomerEmail); got != "a@example.com" {
		t.Errorf("CustomerEmail = %q; want a@example.com", got)
	}
	if params.Customer != nil {
		t.Errorf("Customer = %q; want unset when CustomerID is empty", stripe.StringValue(params.Customer))
	}
}

func TestCheckoutSessionParamsWithExistingCustomer(t *testing.T) {
	p := CheckoutParams{
		Namespace:     "acme",
		CustomerID:    "cus_123",
		CustomerEmail: "ignored@example.com",
		Interval:      "annual",
		Quantity:      1,
		SuccessURL:    "https://gitstack.sh/buy/success?ns=acme",
		CancelURL:     "https://gitstack.sh/buy?canceled=1",
	}
	params := checkoutSessionParams(p, "price_456")

	if got := stripe.StringValue(params.Customer); got != "cus_123" {
		t.Errorf("Customer = %q; want cus_123", got)
	}
	if params.CustomerEmail != nil {
		t.Errorf("CustomerEmail = %q; want unset when CustomerID is present", stripe.StringValue(params.CustomerEmail))
	}
}
