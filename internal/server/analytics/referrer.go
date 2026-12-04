package analytics

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// RefParam is the query parameter that carries a landing visit's referring
// domain from a site page's Sign up link through /login to
// /auth/github/start, for visits that came with no utm_* tags.
const RefParam = "ref"

// maxHostLen is the longest DNS name (RFC 1035).
const maxHostLen = 253

// hostPattern is a lowercase DNS name: dot-separated labels of letters,
// digits and inner hyphens, each at most 63 long.
var hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// normalizeHost lowercases h and returns it when it is a valid hostname,
// else "".
func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "" || len(h) > maxHostLen || !hostPattern.MatchString(h) {
		return ""
	}
	return h
}

// requestHost is r's host without its port, lowercased.
func requestHost(r *http.Request) string {
	h := r.Host
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(h)
}

// ReferringDomain returns the host of r's Referer when it is another site,
// lowercased and without a port: "www.linkedin.com" for a click from a
// LinkedIn post. It is "" for no Referer, an unparseable one, or one on r's
// own host. Browsers send only the origin across sites by default, and the
// host is all this keeps of it.
func ReferringDomain(r *http.Request) string {
	ref, err := url.Parse(r.Referer())
	if err != nil {
		return ""
	}
	h := normalizeHost(ref.Hostname())
	if h == "" || h == requestHost(r) {
		return ""
	}
	return h
}

// LandingReferrer returns the referring domain of the visit that led to r:
// r's own ref parameter when it is a valid hostname (a site page's Sign up
// link forwards it), else ReferringDomain(r).
func LandingReferrer(r *http.Request) string {
	if h := normalizeHost(r.URL.Query().Get(RefParam)); h != "" {
		return h
	}
	return ReferringDomain(r)
}

// LandingAttribution is the encoded query a Sign up or Sign in link carries
// so the signup event can say where the visitor came from: the landing
// visit's utm_* tags (LandingUTM) when it has any, else ref=<referring
// domain> (LandingReferrer), else "". The site keeps no cookies, so the
// link is the only way to carry it.
func LandingAttribution(r *http.Request) string {
	if p := LandingUTM(r); p != nil {
		return encodeParams(p)
	}
	if h := LandingReferrer(r); h != "" {
		return encodeParams(map[string]string{RefParam: h})
	}
	return ""
}
