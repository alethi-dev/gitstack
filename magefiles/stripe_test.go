//go:build mage

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestStripeCreds(t *testing.T) {
	dir := t.TempDir()
	credsFile := filepath.Join(dir, ".env.local.github")
	body := "GITSTACK_STRIPE_SECRET_KEY=\"sk_test_abc\"\n" +
		"GITSTACK_STRIPE_PRICE_PRO_MONTHLY=price_m\n" +
		"GITSTACK_STRIPE_PRICE_PRO_ANNUAL=price_a\n" +
		"UNRELATED=ignored\n"
	if err := os.WriteFile(credsFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := stripeCreds(Profile{StripeCredsFile: credsFile})
	want := stripeConfig{SecretKey: "sk_test_abc", PriceMonthly: "price_m", PriceAnnual: "price_a"}
	if got != want {
		t.Fatalf("stripeCreds = %+v; want %+v", got, want)
	}
}

func TestStripeCredsMissingFile(t *testing.T) {
	// An absent .env.local.github (a plain sandbox) must report no secret key, not error.
	got := stripeCreds(Profile{StripeCredsFile: filepath.Join(t.TempDir(), "nope")})
	if got.SecretKey != "" {
		t.Fatalf("expected empty secret key for missing creds file, got %q", got.SecretKey)
	}
}

func TestStripeConfigEnv(t *testing.T) {
	cfg := stripeConfig{SecretKey: "sk_test_abc", PriceMonthly: "price_m", PriceAnnual: "price_a"}
	got := cfg.env("whsec_xyz")
	want := []string{
		"GITSTACK_STRIPE_SECRET_KEY=sk_test_abc",
		"GITSTACK_STRIPE_WEBHOOK_SECRET=whsec_xyz",
		"GITSTACK_STRIPE_PRICE_PRO_MONTHLY=price_m",
		"GITSTACK_STRIPE_PRICE_PRO_ANNUAL=price_a",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v;\n want %v", got, want)
	}
}

func TestStripeConfigEnvDisabled(t *testing.T) {
	// Missing either half must yield nil (billing disabled), never a
	// half-configured server with billing on but webhooks unverifiable.
	if env := (stripeConfig{PriceMonthly: "price_m"}).env("whsec_xyz"); env != nil {
		t.Fatalf("expected nil env without a secret key, got %v", env)
	}
	if env := (stripeConfig{SecretKey: "sk_test_abc"}).env(""); env != nil {
		t.Fatalf("expected nil env without a webhook secret, got %v", env)
	}
}
