//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pkg/errors"
)

// Local Stripe test-mode wiring. The three stored values (the secret key and the
// two price ids) live in one place, the dev profile's .env.local.github
// (Profile.StripeCredsFile), shared by the sandbox and dev run modes so the two
// never drift. The webhook signing secret is NOT stored: it is derived from the
// Stripe CLI on each start (`stripe listen --print-secret`), which returns the
// same stable secret the live forwarder signs with.
//
// Everything here degrades to a no-op when no secret key is present or the Stripe
// CLI is not installed, leaving billing disabled exactly as a server started with
// no Stripe keys -- so non-billing sandboxes are unaffected.

// The forwarder's pid/log live next to the server's, derived from ServerDir so
// Profile itself stays unchanged (same convention as the smee proxy).
func stripeListenPIDFile(p Profile) string { return filepath.Join(p.ServerDir, "stripe-listen.pid") }
func stripeListenLogFile(p Profile) string { return filepath.Join(p.ServerDir, "stripe-listen.log") }

// stripeConfig is the stored Stripe test credentials. The webhook secret is
// excluded on purpose -- it is derived from the CLI, never stored.
type stripeConfig struct {
	SecretKey    string
	PriceMonthly string
	PriceAnnual  string
}

// stripeCreds reads the stored Stripe values from the creds file. Pure I/O, no
// CLI. A missing file or key yields an empty string, so an absent
// .env.local.github (a plain sandbox) simply reports no secret key.
func stripeCreds(p Profile) stripeConfig {
	get := func(k string) string {
		v, err := readEnvValue(p.StripeCredsFile, k)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(v)
	}
	return stripeConfig{
		SecretKey:    get("GITSTACK_STRIPE_SECRET_KEY"),
		PriceMonthly: get("GITSTACK_STRIPE_PRICE_PRO_MONTHLY"),
		PriceAnnual:  get("GITSTACK_STRIPE_PRICE_PRO_ANNUAL"),
	}
}

// env builds the GITSTACK_STRIPE_* pairs to inject into the server process,
// given a resolved webhook secret. Returns nil unless both a secret key and a
// webhook secret are present, so the server never sees a half-configured Stripe
// (billing endpoints enabled but webhooks unverifiable). Pure.
func (c stripeConfig) env(webhookSecret string) []string {
	if c.SecretKey == "" || webhookSecret == "" {
		return nil
	}
	env := []string{
		"GITSTACK_STRIPE_SECRET_KEY=" + c.SecretKey,
		"GITSTACK_STRIPE_WEBHOOK_SECRET=" + webhookSecret,
	}
	if c.PriceMonthly != "" {
		env = append(env, "GITSTACK_STRIPE_PRICE_PRO_MONTHLY="+c.PriceMonthly)
	}
	if c.PriceAnnual != "" {
		env = append(env, "GITSTACK_STRIPE_PRICE_PRO_ANNUAL="+c.PriceAnnual)
	}
	return env
}

// stripeEnv resolves the Stripe env vars for a server start: reads the stored
// creds, derives the webhook secret from the CLI, and returns the pairs to append
// to the server process env. Returns nil (billing disabled) when no secret key is
// set or the webhook secret can't be derived (e.g. the Stripe CLI is missing),
// printing why in the latter case.
func stripeEnv(p Profile) []string {
	cfg := stripeCreds(p)
	if cfg.SecretKey == "" {
		return nil
	}
	whsec, err := stripeWebhookSecret(cfg.SecretKey)
	if err != nil {
		fmt.Printf("stripe: %v -- billing left disabled\n", err)
		return nil
	}
	return cfg.env(whsec)
}

// stripeWebhookSecret derives the Stripe CLI's stable webhook signing secret via
// `stripe listen --print-secret`. It needs the Stripe CLI on PATH and the
// (test-mode) secret key to authenticate.
func stripeWebhookSecret(secretKey string) (string, error) {
	bin, err := exec.LookPath("stripe")
	if err != nil {
		return "", errors.New("Stripe CLI not on PATH (brew install stripe/stripe-cli/stripe)")
	}
	out, err := exec.Command(bin, "listen", "--api-key", secretKey, "--print-secret").Output()
	if err != nil {
		return "", errors.Wrap(err, "stripe listen --print-secret")
	}
	whsec := strings.TrimSpace(string(out))
	if !strings.HasPrefix(whsec, "whsec_") {
		return "", errors.Errorf("stripe --print-secret returned unexpected output %q", whsec)
	}
	return whsec, nil
}

// startStripeListen launches `stripe listen --forward-to <server>/hooks/stripe`
// in the background so test webhooks reach the local server (Stripe can't POST to
// localhost). Mirrors startProxy: detached process group, output to a log, pid to
// a pid file. No-op when Stripe is not configured, the CLI is missing, or the
// forwarder is already running.
func startStripeListen(_ context.Context, p Profile) error {
	cfg := stripeCreds(p)
	if cfg.SecretKey == "" {
		return nil // no Stripe creds -- billing disabled, nothing to forward
	}
	bin, err := exec.LookPath("stripe")
	if err != nil {
		fmt.Println("stripe: CLI not on PATH -- skipping webhook forwarder (billing disabled)")
		return nil
	}
	if stripeListenAlive(p) {
		return nil
	}
	target := p.BaseURL() + "/hooks/stripe"
	logf, err := os.Create(stripeListenLogFile(p))
	if err != nil {
		return errors.Wrap(err, "create stripe listen log")
	}
	defer logf.Close()
	c := exec.Command(bin, "listen", "--api-key", cfg.SecretKey, "--forward-to", target)
	c.Stdout, c.Stderr = logf, logf
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // survive mage exit
	if err := c.Start(); err != nil {
		return errors.Wrap(err, "start stripe listen")
	}
	fmt.Printf("stripe: webhook forwarder -> %s\n", target)
	return writePID(stripeListenPIDFile(p), c.Process.Pid)
}

// stopStripeListen signals the recorded forwarder process group and removes the
// pid file. No-op if not running. Mirrors stopProxy.
func stopStripeListen(p Profile) error {
	pid, err := readPID(stripeListenPIDFile(p))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if perr := syscall.Kill(-pid, syscall.SIGTERM); perr != nil {
		if proc, ferr := os.FindProcess(pid); ferr == nil {
			_ = proc.Signal(syscall.SIGTERM)
		}
	}
	return os.Remove(stripeListenPIDFile(p))
}

// stripeListenAlive reports whether the recorded forwarder pid is a live process.
func stripeListenAlive(p Profile) bool {
	pid, err := readPID(stripeListenPIDFile(p))
	if err != nil {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}
