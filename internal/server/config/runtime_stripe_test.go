package config

import "testing"

func TestRuntimeStripeDefaults(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch: t.TempDir()}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.Stripe.SecretKey != "" {
		t.Errorf("SecretKey = %q, want empty", rt.Config.Stripe.SecretKey)
	}
	if rt.Config.Stripe.WebhookSecret != "" {
		t.Errorf("WebhookSecret = %q, want empty", rt.Config.Stripe.WebhookSecret)
	}
	if rt.Config.Stripe.PriceProMonthly != "" {
		t.Errorf("PriceProMonthly = %q, want empty", rt.Config.Stripe.PriceProMonthly)
	}
	if rt.Config.Stripe.PriceProAnnual != "" {
		t.Errorf("PriceProAnnual = %q, want empty", rt.Config.Stripe.PriceProAnnual)
	}
}

func TestRuntimeStripeConfigured(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch:        t.TempDir(),
		StripeSecretKey:       " sk_test_abc123 ",
		StripeWebhookSecret:   " whsec_abc123 ",
		StripePriceProMonthly: " price_monthly_123 ",
		StripePriceProAnnual:  " price_annual_123 ",
	}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.Stripe.SecretKey != "sk_test_abc123" {
		t.Errorf("SecretKey = %q, want whitespace trimmed", rt.Config.Stripe.SecretKey)
	}
	if rt.Config.Stripe.WebhookSecret != "whsec_abc123" {
		t.Errorf("WebhookSecret = %q, want whitespace trimmed", rt.Config.Stripe.WebhookSecret)
	}
	if rt.Config.Stripe.PriceProMonthly != "price_monthly_123" {
		t.Errorf("PriceProMonthly = %q, want whitespace trimmed", rt.Config.Stripe.PriceProMonthly)
	}
	if rt.Config.Stripe.PriceProAnnual != "price_annual_123" {
		t.Errorf("PriceProAnnual = %q, want whitespace trimmed", rt.Config.Stripe.PriceProAnnual)
	}
}
