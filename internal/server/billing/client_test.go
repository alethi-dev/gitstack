package billing

import (
	"testing"

	"github.com/stripe/stripe-go/v82/webhook"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

func TestNewClientDisabledWhenSecretKeyEmpty(t *testing.T) {
	c := NewClient(config.StripeConfig{
		PriceProMonthly: "price_monthly_123",
		PriceProAnnual:  "price_annual_123",
	})
	if c.Enabled() {
		t.Error("Enabled() = true, want false with no secret key")
	}
}

func TestNewClientEnabledWhenSecretKeySet(t *testing.T) {
	c := NewClient(config.StripeConfig{
		SecretKey:       "sk_test_123",
		PriceProMonthly: "price_monthly_123",
		PriceProAnnual:  "price_annual_123",
	})
	if !c.Enabled() {
		t.Error("Enabled() = false, want true with a secret key set")
	}
}

func TestWebhookSecret(t *testing.T) {
	c := NewClient(config.StripeConfig{WebhookSecret: "whsec_abc"})
	if got := c.WebhookSecret(); got != "whsec_abc" {
		t.Errorf("WebhookSecret() = %q, want %q", got, "whsec_abc")
	}
}

func TestPriceID(t *testing.T) {
	c := NewClient(config.StripeConfig{
		SecretKey:       "sk_test_123",
		PriceProMonthly: "price_monthly_123",
		PriceProAnnual:  "price_annual_123",
	})

	tests := []struct {
		name     string
		interval string
		wantID   string
		wantOK   bool
	}{
		{"monthly", "monthly", "price_monthly_123", true},
		{"annual", "annual", "price_annual_123", true},
		{"unknown interval", "quarterly", "", false},
		{"empty interval", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, ok := c.PriceID(tt.interval)
			if id != tt.wantID || ok != tt.wantOK {
				t.Errorf("PriceID(%q) = (%q, %v), want (%q, %v)", tt.interval, id, ok, tt.wantID, tt.wantOK)
			}
		})
	}
}

func TestPriceIDUnconfigured(t *testing.T) {
	// Secret key set but prices unconfigured: ok must be false, not a panic
	// or a blank-but-"ok" ID.
	c := NewClient(config.StripeConfig{SecretKey: "sk_test_123"})
	if id, ok := c.PriceID("monthly"); ok || id != "" {
		t.Errorf("PriceID(monthly) = (%q, %v), want (\"\", false) when unconfigured", id, ok)
	}
}

// TestVerifyWebhook uses stripe-go's own signed-test-payload helper (rather
// than hand-rolling HMACs) to prove ConstructEvent-backed verification
// actually round-trips a valid signature and rejects a tampered payload.
func TestVerifyWebhook(t *testing.T) {
	const secret = "whsec_test_123"
	c := NewClient(config.StripeConfig{SecretKey: "sk_test_123", WebhookSecret: secret})

	// api_version must match the pinned stripe-go SDK's expected train
	// (ConstructEvent rejects a mismatch) -- in production this is the API
	// version configured on the Stripe webhook endpoint itself, a wave-4
	// launch-checklist setup detail, not something this code chooses.
	payload := []byte(`{"id":"evt_1","type":"checkout.session.completed","api_version":"2025-08-27.basil","data":{"object":{}}}`)
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: secret})

	event, err := c.VerifyWebhook(signed.Payload, signed.Header)
	if err != nil {
		t.Fatalf("VerifyWebhook(valid signature): %v", err)
	}
	if event.ID != "evt_1" {
		t.Errorf("event.ID = %q; want evt_1", event.ID)
	}

	// Tampered body: same header, different payload -> signature no longer matches.
	if _, err := c.VerifyWebhook([]byte(`{"id":"evt_2","type":"checkout.session.completed","api_version":"2025-08-27.basil","data":{"object":{}}}`), signed.Header); err == nil {
		t.Error("VerifyWebhook(tampered payload) = nil error; want a signature mismatch")
	}

	// Wrong secret entirely.
	wrongSigned := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: "whsec_other"})
	if _, err := c.VerifyWebhook(payload, wrongSigned.Header); err == nil {
		t.Error("VerifyWebhook(wrong secret) = nil error; want a signature mismatch")
	}
}

func TestVerifyWebhookNilClientFailsClosed(t *testing.T) {
	var c *Client
	if _, err := c.VerifyWebhook([]byte(`{}`), "t=1,v1=abc"); err == nil {
		t.Error("VerifyWebhook on nil *Client = nil error; want an error")
	}
}

func TestClientTestMode(t *testing.T) {
	tests := []struct {
		name      string
		secretKey string
		want      bool
	}{
		{"test key", "sk_test_123", true},
		{"live key", "sk_live_123", false},
		{"unconfigured", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewClient(config.StripeConfig{SecretKey: tt.secretKey})
			if got := c.TestMode(); got != tt.want {
				t.Errorf("TestMode() with SecretKey=%q = %v, want %v", tt.secretKey, got, tt.want)
			}
		})
	}
}

func TestNilClientIsSafe(t *testing.T) {
	var c *Client
	if c.Enabled() {
		t.Error("Enabled() on nil *Client = true, want false")
	}
	if got := c.WebhookSecret(); got != "" {
		t.Errorf("WebhookSecret() on nil *Client = %q, want \"\"", got)
	}
	if id, ok := c.PriceID("monthly"); ok || id != "" {
		t.Errorf("PriceID(monthly) on nil *Client = (%q, %v), want (\"\", false)", id, ok)
	}
	if c.TestMode() {
		t.Error("TestMode() on nil *Client = true, want false")
	}
}
