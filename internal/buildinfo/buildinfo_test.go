package buildinfo

import (
	"regexp"
	"testing"

	"github.com/alethi-dev/gitstack/internal/protocol"
)

func TestResolveVersion(t *testing.T) {
	for _, c := range []struct{ version, build, want string }{
		// Unstamped, and stamped empty: left alone.
		{"dev", "", "dev"},
		{"", "", ""},
		// goreleaser and release images: an exact version wins.
		{"0.11.0", "", "0.11.0"},
		{"0.11.0", "2026.11.01.a1b2c3d", "0.11.0"},
		// Hosted builds: Release plus the build metadata.
		{"dev", "2026.11.01.a1b2c3d", Release + "+2026.11.01.a1b2c3d"},
	} {
		if got := resolveVersion(c.version, c.build); got != c.want {
			t.Errorf("resolveVersion(%q, %q) = %q; want %q", c.version, c.build, got, c.want)
		}
	}
}

// Release must be a plain release version: the release workflow compares it
// with the tag, and build metadata is appended to it.
func TestReleaseIsPlainSemver(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Release) {
		t.Fatalf("Release = %q; want X.Y.Z", Release)
	}
	hosted := resolveVersion("dev", "2026.11.01.a1b2c3d")
	if protocol.Compare(hosted, Release) != 0 {
		t.Fatalf("Compare(%q, %q) != 0; build metadata must not change precedence", hosted, Release)
	}
}

// The floors are plain release versions no newer than Release: a floor
// above it would refuse the build's own other half.
func TestFloorsArePlainAndNotAboveRelease(t *testing.T) {
	for name, v := range map[string]string{"MinClient": MinClient, "MinServer": MinServer} {
		if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) {
			t.Errorf("%s = %q; want X.Y.Z", name, v)
		}
		if protocol.Compare(v, Release) > 0 {
			t.Errorf("%s = %q is above Release %q", name, v, Release)
		}
	}
}
