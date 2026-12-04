package protocol

import (
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.3", 0},
		{"1.2.3", "1.2.4", -1},
		{"1.10.0", "1.9.9", 1},
		{"v1.2.3", "1.2.3", 0}, // leading v stripped
		{"2.0.0", "1.99.99", 1},
		{"1.2", "1.2.0", 0},     // missing segments are zero
		{"devel", "1.0.0", 0},   // unparseable → compatible
		{"dev", "0.12.0", 0},    // the unstamped default → compatible
		{"", "1.0.0", 0},        // empty → compatible
		{"1.0.0", "garbage", 0}, // unparseable other side → compatible
		{"1.2.3-", "1.2.3", 0},  // empty prerelease field → unparseable

		// Prereleases sort below their release, by semver's field rules.
		{"1.2.3-devel", "1.2.3", -1},
		{"1.2.3", "1.2.3-devel", 1},
		{"0.10.2-devel", "0.10.1", 1}, // a GoReleaser snapshot of the next patch
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"1.0.0-alpha.1", "1.0.0-alpha.beta", -1}, // numeric below alphanumeric
		{"1.0.0-alpha.beta", "1.0.0-beta", -1},
		{"1.0.0-beta.2", "1.0.0-beta.11", -1}, // numeric fields compare as numbers
		{"1.0.0-rc.1", "1.0.0-rc.1", 0},

		// Build metadata has no precedence.
		{"0.12.0+2026.11.01.a1b2c3d", "0.12.0", 0},
		{"0.12.0+2026.11.01.a1b2c3d", "0.12.0+2026.11.02.0f0f0f0", 0},
		{"0.12.0+2026.11.01.a1b2c3d", "0.12.1", -1},
		{"0.12.0-rc.1+build-7", "0.12.0-rc.1", 0},
		{"0.12.0+build-7", "0.12.0", 0}, // a hyphen in metadata is not a prerelease

		// A server build ID from before release stamping reads as the
		// version 2026.10.18, newer than any release.
		{"2026.10.18-05db118", "0.12.0", 1},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestValid(t *testing.T) {
	for _, v := range []string{
		"0.10.1", "0.12.0+2026.11.01.a1b2c3d", "0.12.0-rc.1", "1.0.0-alpha-1+b.2",
		"2026.10.18-05db118", "2026.11.02-29bc1c8", // hosted build IDs from before release stamping
	} {
		if !Valid(v) {
			t.Errorf("Valid(%q) = false; want true", v)
		}
	}
	for _, v := range []string{
		"", "dev", "devel", "v0.10.1", "0.10", "0.10.1.4", "0.10.1 ", "0.10.1\x1b[2J",
		"0.10.1+", "0.10.1-", "0.10.1-a..b",
		"0.10.1+" + strings.Repeat("a", 60),
	} {
		if Valid(v) {
			t.Errorf("Valid(%q) = true; want false", v)
		}
	}
}
