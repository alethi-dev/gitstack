package config

import (
	"strings"
	"testing"
)

func TestRuntimeUsagePingURL(t *testing.T) {
	for _, tc := range []struct {
		env, want, err string
	}{
		{"", DefaultUsagePingURL, ""},
		{"  ", DefaultUsagePingURL, ""},
		{" http://127.0.0.1:9999/v1/ping/gitstack ", "http://127.0.0.1:9999/v1/ping/gitstack", ""},
		{"https://usage.example.com/v1/ping/gitstack", "https://usage.example.com/v1/ping/gitstack", ""},
		{"usage.example.com/v1/ping", "", "GITSTACK_USAGE_PING_URL"},
		{"ftp://usage.example.com/", "", "GITSTACK_USAGE_PING_URL"},
		{"https://", "", "GITSTACK_USAGE_PING_URL"},
	} {
		raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock", StorageScratch: t.TempDir(), UsagePingURL: tc.env}
		rt, err := runtimeFromEnv(raw, "")
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("GITSTACK_USAGE_PING_URL=%q: err = %v; want a refusal naming the variable", tc.env, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("GITSTACK_USAGE_PING_URL=%q: %v", tc.env, err)
			continue
		}
		if rt.Config.UsagePingURL != tc.want {
			t.Errorf("GITSTACK_USAGE_PING_URL=%q: UsagePingURL = %q; want %q", tc.env, rt.Config.UsagePingURL, tc.want)
		}
	}
}
