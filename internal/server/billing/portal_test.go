package billing

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// TestCreatePortalSessionDisabledClient asserts a disabled client (no secret
// key configured) refuses to build a portal session rather than panicking on
// a nil Stripe SDK handle. A live round-trip against Stripe is manual QA --
// this repo's sandbox has no network path to the Stripe API and the SDK
// offers no injectable test backend via NewClient(cfg.SecretKey).
func TestCreatePortalSessionDisabledClient(t *testing.T) {
	c := NewClient(config.StripeConfig{})
	if c.Enabled() {
		t.Fatal("client should be disabled with no secret key")
	}
	if _, err := c.CreatePortalSession(context.Background(), "cus_123", "https://example.com/settings/billing"); err == nil {
		t.Error("CreatePortalSession on a disabled client = nil error, want an error")
	}
}

// TestCreatePortalSessionNilClient asserts the nil-*Client safety pattern
// (Enabled/WebhookSecret/PriceID) extends to CreatePortalSession.
func TestCreatePortalSessionNilClient(t *testing.T) {
	var c *Client
	if _, err := c.CreatePortalSession(context.Background(), "cus_123", "https://example.com/settings/billing"); err == nil {
		t.Error("CreatePortalSession on a nil *Client = nil error, want an error")
	}
}
