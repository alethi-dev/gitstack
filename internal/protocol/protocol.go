// Package protocol defines the CLI↔server version-handshake contract:
// the header names both sides use and a tolerant semver comparator.
package protocol

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	// HeaderClient is sent by the CLI on every API request.
	HeaderClient = "X-GS-Client-Version"
	// HeaderServer is set by the server on every API response.
	HeaderServer = "X-GS-Server-Version"
	// HeaderMinClient advertises the oldest client version the server
	// supports. Empty means the server does not enforce a floor.
	HeaderMinClient = "X-GS-Min-Client-Version"
	// HeaderLatestClient advertises the newest released gs binary version,
	// as learned by the server from the public release repo. Purely
	// informational: clients use it to nudge a soft "update available",
	// distinct from HeaderMinClient which enforces a hard floor. Empty or
	// absent means the server has no latest-release info to share.
	HeaderLatestClient = "X-GS-Latest-Client-Version"
	// HeaderRepoMoved is set on the redirect the server answers for a
	// renamed repo's old name: the repo's name now, "ns/name".
	HeaderRepoMoved = "X-GS-Repo-Moved"
)

// MaxVersionLen caps a version a peer sends. Real ones are a few dozen
// bytes at most ("0.12.0+2026.11.01.a1b2c3d").
const MaxVersionLen = 64

// semverRE is a semver 2.0.0 version: X.Y.Z, an optional prerelease and
// optional build metadata, no leading "v". It allows leading zeros in X.Y.Z,
// which semver does not, so a hosted build ID from before release stamping
// ("2026.11.02-29bc1c8") still reads as a version.
var semverRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+` +
	`(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// Valid reports whether v is a version (semverRE) of at most MaxVersionLen
// bytes. It is how either side checks a version it was sent or configured
// before trusting it; "dev" and other unstamped values are not valid, and
// callers that accept them say so.
func Valid(v string) bool {
	return len(v) <= MaxVersionLen && semverRE.MatchString(v)
}

// Compare returns -1, 0, or 1 ordering a against b by semver precedence.
//
//   - A leading "v" is dropped, and a missing minor or patch counts as 0.
//   - A prerelease sorts below its release ("0.12.0-rc.1" < "0.12.0"), and
//     prereleases compare field by field as semver says: numeric fields
//     numerically and below alphanumeric ones, which compare as text.
//   - Build metadata, everything after "+", is ignored, so a hosted build
//     "0.12.0+2026.11.01.a1b2c3d" equals "0.12.0".
//   - Unparseable or empty versions (dev builds, "devel") compare equal to
//     everything, so version checks never break development workflows.
func Compare(a, b string) int {
	av, aok := parse(a)
	bv, bok := parse(b)
	if !aok || !bok {
		return 0
	}
	for i := 0; i < 3; i++ {
		if av.core[i] != bv.core[i] {
			return sign(av.core[i] - bv.core[i])
		}
	}
	return comparePrerelease(av.pre, bv.pre)
}

type version struct {
	core [3]int
	pre  []string // dot-separated prerelease fields; nil for a release
}

func parse(s string) (version, bool) {
	var out version
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i] // build metadata has no precedence
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre := strings.Split(s[i+1:], ".")
		for _, f := range pre {
			if f == "" {
				return out, false
			}
		}
		out.pre = pre
		s = s[:i]
	}
	if s == "" {
		return out, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out.core[i] = n
	}
	return out, true
}

// comparePrerelease orders two prerelease field lists by semver's rules. A
// release (no fields) sorts above any prerelease of the same core version.
func comparePrerelease(a, b []string) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		return 1
	case len(b) == 0:
		return -1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := compareField(a[i], b[i]); c != 0 {
			return c
		}
	}
	return sign(len(a) - len(b))
}

func compareField(a, b string) int {
	an, aNum := numeric(a)
	bn, bNum := numeric(b)
	switch {
	case aNum && bNum:
		return sign(an - bn)
	case aNum:
		return -1 // numeric fields sort below alphanumeric ones
	case bNum:
		return 1
	}
	return strings.Compare(a, b)
}

// numeric reports whether f is all digits, and its value. A field too long
// for an int compares as text, which still orders same-length digit runs.
func numeric(f string) (int, bool) {
	for _, c := range f {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(f)
	if err != nil {
		return 0, false
	}
	return n, true
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
