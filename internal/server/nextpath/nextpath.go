// Package nextpath holds the one rule for a ?next redirect target: a path
// on this server, never something a browser would send to another host.
// The login flow (ui/server) and the GitHub sign-in and app flows
// (internal/server/httpapi) both use it, so the two cannot drift.
package nextpath

import (
	"net/url"
	"strings"
	"unicode"
)

// Fallback is where a refused next goes.
const Fallback = "/dashboard"

// MaxLen is the longest next kept. A next rides in server-side sign-in
// state (the GitHub OAuth states, pending signups, OIDC sign-ins), so its
// length bounds what an anonymous request can park there; real deep links
// are far shorter.
const MaxLen = 2048

// Safe returns next when it is a path on this server, else Fallback.
//
// Go's url.Parse is not enough on its own: it reads "/\evil.com" as a path
// with no host, while browsers treat "\" as "/" in http(s) URLs and send
// that redirect to evil.com. Browsers also drop tab and newline anywhere
// in a URL, so "/\t/evil.com" becomes "//evil.com". So next must start
// with "/" and must not:
//   - contain "\" anywhere,
//   - contain a control character or any whitespace but a plain space,
//   - start with "//", even once its spaces are removed ("/ /evil.com"),
//   - parse with a scheme or a host.
//
// A plain space (U+0020) inside the path is allowed: signed-out deep
// links put the decoded path in ?next, and file names have spaces.
// Browsers percent-encode it, so "/ evil.com" stays on this server. Other
// Unicode whitespace (U+00A0 included) is refused: real paths almost
// never carry it, and trimming code may treat it as a space.
//
// A percent-encoded backslash ("/%5Cevil.com") is allowed: browsers keep
// it encoded in the path, so it stays on this server.
//
// A next longer than MaxLen is refused too.
func Safe(next string) string {
	if len(next) > MaxLen || !strings.HasPrefix(next, "/") || strings.HasPrefix(strings.ReplaceAll(next, " ", ""), "//") {
		return Fallback
	}
	if strings.ContainsFunc(next, func(r rune) bool {
		return r == '\\' || unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ')
	}) {
		return Fallback
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return Fallback
	}
	return next
}

// OffHost reports whether a browser would read the path p, used as a
// redirect target, as a URL on another host: it starts with "//" or "/\"
// once the tabs and newlines a browser drops from a URL are removed. It is
// the redirect-target check without Safe's length cap, for redirects whose
// target the server builds itself.
func OffHost(p string) bool {
	p = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(p)
	return strings.HasPrefix(p, "//") || strings.HasPrefix(p, `/\`)
}
