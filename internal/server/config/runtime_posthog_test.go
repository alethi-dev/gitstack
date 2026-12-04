package config

import "testing"

func TestRuntimePostHogDefaults(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch: t.TempDir(), PostHogHost: "https://us.i.posthog.com"}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.PostHog.APIKey != "" {
		t.Errorf("APIKey = %q, want empty", rt.Config.PostHog.APIKey)
	}
	if rt.Config.PostHog.Host != "https://us.i.posthog.com" {
		t.Errorf("Host = %q", rt.Config.PostHog.Host)
	}
	if rt.Config.PostHog.ProjectURL != "" {
		t.Errorf("ProjectURL = %q, want empty (admin links hidden)", rt.Config.PostHog.ProjectURL)
	}
}

func TestRuntimePostHogConfigured(t *testing.T) {
	// Hosted: a self-host drops the key (TestSelfHostDropsAnalyticsKeys).
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock", Hosted: true,
		StorageScratch: t.TempDir(), PostHogAPIKey: "phc_abc",
		PostHogHost:       "https://us.i.posthog.com/",
		PostHogProjectURL: "https://us.posthog.com/project/123/"}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.PostHog.APIKey != "phc_abc" {
		t.Errorf("APIKey = %q", rt.Config.PostHog.APIKey)
	}
	if rt.Config.PostHog.Host != "https://us.i.posthog.com" {
		t.Errorf("Host = %q, want trailing slash trimmed", rt.Config.PostHog.Host)
	}
	if rt.Config.PostHog.ProjectURL != "https://us.posthog.com/project/123" {
		t.Errorf("ProjectURL = %q, want trailing slash trimmed", rt.Config.PostHog.ProjectURL)
	}
}
