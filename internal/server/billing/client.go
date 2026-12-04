// Package billing integrates Stripe: customer/subscription state, the
// checkout and portal flows, and the effective-plan resolver.
package billing

import (
	"context"
	"errors"
	"strings"

	"github.com/stripe/stripe-go/v82"
	"github.com/stripe/stripe-go/v82/webhook"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// Client wraps the Stripe SDK so later billing code never touches the SDK
// directly outside this package. The zero value is not usable; construct
// with NewClient. A nil *Client (an unwired Server.billing field) is also
// safe: Enabled/WebhookSecret/PriceID all treat it as disabled.
type Client struct {
	sdk *stripe.Client

	// webhookSecret and the two price IDs are configuration, not secrets in
	// themselves (except webhookSecret, which must never be logged).
	webhookSecret string
	priceMonthly  string
	priceAnnual   string

	// testMode is true when cfg.SecretKey is a Stripe test-mode key
	// (sk_test_...). Stripe's dashboard needs a /test/ path segment for
	// customers/subscriptions created under a test key -- see TestMode and
	// DashboardCustomerURL.
	testMode bool
}

// NewClient returns a Client. When cfg.SecretKey is empty the client is
// disabled: Enabled() reports false and no Stripe calls are ever made.
// Mirrors the Resend log-only pattern (internal/server/email/client.go).
func NewClient(cfg config.StripeConfig) *Client {
	c := &Client{
		webhookSecret: cfg.WebhookSecret,
		priceMonthly:  cfg.PriceProMonthly,
		priceAnnual:   cfg.PriceProAnnual,
		testMode:      strings.HasPrefix(cfg.SecretKey, "sk_test_"),
	}
	if cfg.SecretKey != "" {
		c.sdk = stripe.NewClient(cfg.SecretKey)
	}
	return c
}

// Enabled reports whether Stripe billing is configured (a secret key was
// set). False means every billing surface stays inert. Safe to call on a
// nil *Client (an unwired Server.billing field): reports false.
func (c *Client) Enabled() bool { return c != nil && c.sdk != nil }

// TestMode reports whether the configured secret key is a Stripe test-mode
// key (sk_test_...), so callers building a Stripe dashboard deep link know
// whether to add the /test/ path segment. Safe to call on a nil *Client:
// returns false, matching Enabled/WebhookSecret's existing pattern.
func (c *Client) TestMode() bool { return c != nil && c.testMode }

// WebhookSecret returns the configured Stripe webhook signing secret (empty
// when unset). This is a secret: never log it. Safe to call on a nil
// *Client: returns "".
func (c *Client) WebhookSecret() string {
	if c == nil {
		return ""
	}
	return c.webhookSecret
}

// PriceID maps interval "monthly"|"annual" to the configured price ID.
// ok=false for unknown intervals or unconfigured prices. Safe to call on a
// nil *Client: returns ("", false).
func (c *Client) PriceID(interval string) (id string, ok bool) {
	if c == nil {
		return "", false
	}
	switch interval {
	case "monthly":
		id = c.priceMonthly
	case "annual":
		id = c.priceAnnual
	default:
		return "", false
	}
	return id, id != ""
}

// VerifyWebhook validates a Stripe webhook delivery's signature and parses
// it into an Event. Keeps the stripe-go webhook package's HMAC verification
// inside this package so httpapi never imports the SDK directly (#182).
// Safe to call on a nil *Client: always fails closed with an error.
func (c *Client) VerifyWebhook(payload []byte, sigHeader string) (stripe.Event, error) {
	if c == nil {
		return stripe.Event{}, errors.New("billing: client not configured")
	}
	return webhook.ConstructEvent(payload, sigHeader, c.webhookSecret)
}

// GetSubscription fetches a subscription by ID from Stripe. Used by the
// webhook Applier to resolve full subscription state (status, price,
// quantity, current period end) off a checkout.session.completed event,
// whose embedded subscription reference is unexpanded (an ID only).
func (c *Client) GetSubscription(ctx context.Context, id string) (*stripe.Subscription, error) {
	if c == nil || c.sdk == nil {
		return nil, errors.New("billing: client not configured")
	}
	return c.sdk.V1Subscriptions.Retrieve(ctx, id, nil)
}
