package config

import (
	"strings"
	"testing"
)

// GITSTACK_MIN_CLIENT_VERSION can raise the built-in floor on gs, never
// lower it; a lower value or a non-version is ignored with a warning.
func TestClientFloor(t *testing.T) {
	for _, c := range []struct {
		env, want, warn string
	}{
		{"", "0.9.0", ""},
		{"0.9.0", "0.9.0", ""},
		{"0.10.0", "0.10.0", ""},
		{"v0.10.0", "0.10.0", ""},
		{" 0.10.0 ", "0.10.0", ""},
		{"0.8.3", "0.9.0", "below this build's floor"},
		{"0.9.0-rc.1", "0.9.0", "below this build's floor"},
		{"latest", "0.9.0", "not a version"},
		{"dev", "0.9.0", "not a version"},
	} {
		got, warn := clientFloor(c.env, "0.9.0")
		if got != c.want {
			t.Errorf("clientFloor(%q) = %q; want %q", c.env, got, c.want)
		}
		if c.warn == "" && warn != "" || c.warn != "" && !strings.Contains(warn, c.warn) {
			t.Errorf("clientFloor(%q) warning = %q; want one containing %q", c.env, warn, c.warn)
		}
	}
}
