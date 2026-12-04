package config

import (
	"slices"
	"strings"
	"testing"
)

func TestHostedFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		raw                    envRuntime
		seed, enforce, metrics bool
		// warnings are substrings, one per warning, in order.
		warnings []string
	}{
		{name: "hosted, nothing else set", raw: envRuntime{Hosted: true}, seed: true, enforce: true, metrics: true},
		{
			name: "production's shape",
			raw:  envRuntime{Hosted: true, PlanEnforce: "true", PostHogAPIKey: "phc", AhrefsAnalyticsKey: "ah", StripeSecretKey: "sk"},
			seed: true, enforce: true, metrics: true,
		},
		{name: "hosted without the demo", raw: envRuntime{Hosted: true, SeedDemo: "false"}, enforce: true, metrics: true},
		{name: "a self-host", raw: envRuntime{}},
		{name: "a self-host that asks for the demo", raw: envRuntime{SeedDemo: "true"}, seed: true},
		{
			name:    "a self-host with hosted settings",
			raw:     envRuntime{PlanEnforce: "1", StripeSecretKey: "sk", PostHogAPIKey: "phc", AhrefsAnalyticsKey: "ah"},
			enforce: true,
			warnings: []string{
				"GITSTACK_PLAN_ENFORCE is on",
				"GITSTACK_STRIPE_SECRET_KEY is set",
				"GITSTACK_POSTHOG_API_KEY is ignored",
				"GITSTACK_AHREFS_ANALYTICS_KEY is ignored",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := hostedFromEnv(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if h.seedDemo != tc.seed || h.planEnforce != tc.enforce || h.analytics != tc.metrics {
				t.Errorf("seed demo %v, plan enforce %v, analytics %v; want %v, %v, %v", h.seedDemo, h.planEnforce, h.analytics, tc.seed, tc.enforce, tc.metrics)
			}
			if len(h.warnings) != len(tc.warnings) {
				t.Fatalf("warnings = %q, want %d", h.warnings, len(tc.warnings))
			}
			for i, w := range tc.warnings {
				if !strings.Contains(h.warnings[i], w) {
					t.Errorf("warning %d = %q, want it to contain %q", i, h.warnings[i], w)
				}
			}
		})
	}
}

func TestHostedFromEnvRefusesABadSwitch(t *testing.T) {
	for _, raw := range []envRuntime{{SeedDemo: "yes"}, {PlanEnforce: "on"}} {
		if _, err := hostedFromEnv(raw); err == nil {
			t.Errorf("hostedFromEnv(%+v) = nil error, want one naming the setting", raw)
		}
	}
}

// TestSelfHostDropsAnalyticsKeys pins that a self-host's config carries no
// analytics key, so no surface that reads one turns on.
func TestSelfHostDropsAnalyticsKeys(t *testing.T) {
	raw := envRuntime{
		SecretKey: "k", StorageScratch: t.TempDir(),
		PostHogAPIKey: "phc", PostHogProjectURL: "https://posthog.test/project/1", AhrefsAnalyticsKey: "ah",
	}
	rt, err := buildRuntime(raw, "", true)
	if err != nil {
		t.Fatal(err)
	}
	cfg := rt.Config
	if cfg.Hosted || cfg.PostHog.APIKey != "" || cfg.PostHog.ProjectURL != "" || cfg.AhrefsAnalyticsKey != "" {
		t.Errorf("self-host config: hosted %v, PostHog %+v, Ahrefs %q; want no analytics", cfg.Hosted, cfg.PostHog, cfg.AhrefsAnalyticsKey)
	}
	if !slices.ContainsFunc(cfg.HostedWarnings, func(w string) bool { return strings.Contains(w, "GITSTACK_POSTHOG_API_KEY") }) {
		t.Errorf("HostedWarnings = %q, want the ignored PostHog key named", cfg.HostedWarnings)
	}

	raw.Hosted = true
	rt, err = buildRuntime(raw, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := rt.Config; !cfg.Hosted || cfg.PostHog.APIKey != "phc" || cfg.AhrefsAnalyticsKey != "ah" || !cfg.SeedDemo || !cfg.Plans.Enforce {
		t.Errorf("hosted config = hosted %v, PostHog %+v, Ahrefs %q, seed %v, enforce %v", cfg.Hosted, cfg.PostHog, cfg.AhrefsAnalyticsKey, cfg.SeedDemo, cfg.Plans.Enforce)
	}
}

func TestPasskeySignupDefaultsOnForASelfHost(t *testing.T) {
	for _, tc := range []struct {
		raw  envRuntime
		want bool
	}{
		{envRuntime{}, true},
		{envRuntime{Hosted: true}, false},
		{envRuntime{Hosted: true, PasskeySignup: "true"}, true},
		{envRuntime{PasskeySignup: "false"}, false},
	} {
		h, err := hostedFromEnv(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if h.passkeySignup != tc.want {
			t.Errorf("hosted %v, GITSTACK_PASSKEY_SIGNUP %q: passkey signup %v; want %v", tc.raw.Hosted, tc.raw.PasskeySignup, h.passkeySignup, tc.want)
		}
	}
}

// Passkey signup open to anyone warns for the signup mode the server
// enforces, naming where it was chosen: GITSTACK_SIGNUP_MODE, or Admin >
// Server.
func TestPasskeySignupWarning(t *testing.T) {
	on := AuthConfig{PasskeySignup: true}
	if w := on.PasskeySignupWarning("open", false); !strings.Contains(w, "GITSTACK_SIGNUP_MODE=open") {
		t.Errorf("open by env: %q", w)
	}
	if w := on.PasskeySignupWarning("open", true); !strings.Contains(w, "Admin > Server") || strings.Contains(w, "GITSTACK_SIGNUP_MODE") {
		t.Errorf("open in Admin > Server: %q", w)
	}
	for _, tc := range []struct {
		auth AuthConfig
		mode string
	}{{on, "closed"}, {on, "allowlist"}, {AuthConfig{}, "open"}, {AuthConfig{PasskeySignup: true, Hosted: true}, "open"}} {
		if w := tc.auth.PasskeySignupWarning(tc.mode, true); w != "" {
			t.Errorf("%+v, %s: %q; want none", tc.auth, tc.mode, w)
		}
	}
}
