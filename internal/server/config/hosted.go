package config

import (
	"fmt"
	"strconv"
	"strings"
)

// GITSTACK_HOSTED is the hosted service, gitstack.sh. Without it the server
// is a self-host: it serves no public site (homepage, docs, blog,
// changelog, legal pages, installer, share cards, newsletter, sitemap),
// seeds no demo repo, enforces no plans and sends no analytics, and its
// accounts sign up with passkeys, since it may have no other sign-in. The
// switches it implies are defaults, so an explicit GITSTACK_SEED_DEMO,
// GITSTACK_PLAN_ENFORCE or GITSTACK_PASSKEY_SIGNUP still wins (docs/design/2026-10-31-open-source.md,
// "The public repo").

// boolOr parses a boolean setting whose default is def: unset (or set but
// empty) is def, anything strconv.ParseBool reads is its value, and
// anything else is an error naming the setting.
func boolOr(name, value string, def bool) (bool, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: %q is not true or false", name, value)
	}
	return b, nil
}

// hostedSettings is what GITSTACK_HOSTED decides, read from the raw env.
type hostedSettings struct {
	seedDemo    bool
	planEnforce bool
	// passkeySignup is GITSTACK_PASSKEY_SIGNUP, default on for a
	// self-host: an invite on a server with only passkeys is redeemed by
	// making one. The hosted service turns it on explicitly.
	passkeySignup bool
	// analytics is whether the PostHog and Ahrefs keys are used.
	analytics bool
	warnings  []string
}

// hostedFromEnv resolves the settings GITSTACK_HOSTED implies and the
// warnings for combinations that contradict it. A warning never refuses a
// start: each names a setting the server ignores or a hosted-only
// behaviour a self-host turned on.
func hostedFromEnv(raw envRuntime) (hostedSettings, error) {
	h := hostedSettings{analytics: raw.Hosted}
	var err error
	if h.seedDemo, err = boolOr("GITSTACK_SEED_DEMO", raw.SeedDemo, raw.Hosted); err != nil {
		return h, err
	}
	if h.planEnforce, err = boolOr("GITSTACK_PLAN_ENFORCE", raw.PlanEnforce, raw.Hosted); err != nil {
		return h, err
	}
	if h.passkeySignup, err = boolOr("GITSTACK_PASSKEY_SIGNUP", raw.PasskeySignup, !raw.Hosted); err != nil {
		return h, err
	}
	if raw.Hosted {
		return h, nil
	}
	if h.planEnforce {
		h.warnings = append(h.warnings, "GITSTACK_PLAN_ENFORCE is on without GITSTACK_HOSTED: this server enforces the hosted plans' limits")
	}
	if strings.TrimSpace(raw.StripeSecretKey) != "" {
		h.warnings = append(h.warnings, "GITSTACK_STRIPE_SECRET_KEY is set without GITSTACK_HOSTED: this server bills through Stripe")
	}
	if strings.TrimSpace(raw.PostHogAPIKey) != "" {
		h.warnings = append(h.warnings, "GITSTACK_POSTHOG_API_KEY is ignored without GITSTACK_HOSTED: a self-host sends no analytics")
	}
	if strings.TrimSpace(raw.AhrefsAnalyticsKey) != "" {
		h.warnings = append(h.warnings, "GITSTACK_AHREFS_ANALYTICS_KEY is ignored without GITSTACK_HOSTED: a self-host serves no public site")
	}
	return h, nil
}
