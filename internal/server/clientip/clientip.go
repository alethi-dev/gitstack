// Package clientip finds the address of the client behind GitStack's
// proxies, for per-IP rate limits, device last-seen IPs and analytics, and
// whether the client's request came over HTTPS.
//
// Each proxy appends the address it received the request from to
// X-Forwarded-For, so only the right end of the header is trustworthy:
// anything to the left of the first hop we don't run can be made up by the
// client. In production a request reaches the app through Railway's edge,
// usually after Cloudflare, so the header reads "<client>, <cloudflare>"
// (or "<anything the client sent>, <client>, <cloudflare>"), and a request
// sent to Railway's edge directly reads "<anything>, <client>". Taking the
// first entry, as the server used to, let any client pick its own IP.
//
// Which proxies are ours is GITSTACK_TRUSTED_PROXIES (Proxies). Set, only
// a listed peer's headers are read, and only past listed hops. Unset, no
// peer is a proxy: the forwarding headers are ignored, a request's client
// IP is the address it connected from, and it is HTTPS only over the
// server's own TLS. Reading them from any peer, as the server once did, let
// a client that reaches the server directly name its own IP.
//
// A hosting platform can put proxies between Cloudflare and the server at
// addresses it does not publish, as Railway does, so no list of proxies
// stays correct there. GITSTACK_CLOUDFLARE_ORIGIN_SECRET (OriginSecret)
// proves a request came through the operator's own Cloudflare instead:
// Cloudflare sets OriginHeader to the secret, and a request that carries
// it is attributed to its Cf-Connecting-Ip. Once the secret is set, a
// request without it never has Cf-Connecting-Ip read.
package clientip

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
)

// cloudflare is Cloudflare's published edge ranges
// (https://www.cloudflare.com/ips-v4/ and /ips-v6/, fetched 2026-10-23).
// A hop from one of them is Cloudflare relaying the request, never the
// client. The list rarely changes; a missing range only means a request
// through it is attributed to that Cloudflare address.
var cloudflare = prefixes(
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
	"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
	"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
	"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
	"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
)

// carrierNAT (100.64.0.0/10) is not covered by netip's IsPrivate but is
// where hosting platforms put internal proxy hops.
var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// private is the "private" keyword of GITSTACK_TRUSTED_PROXIES: RFC 1918
// and IPv6 unique local addresses, loopback, link-local, and carrier-grade
// NAT.
var private = prefixes(
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7",
	"127.0.0.0/8", "::1/128",
	"169.254.0.0/16", "fe80::/10",
	carrierNAT.String(),
)

func prefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}

// UnsetWarning is logged at boot, and reported by check-config, when
// GITSTACK_TRUSTED_PROXIES is not set.
const UnsetWarning = "GITSTACK_TRUSTED_PROXIES is not set, so X-Forwarded-For, Cf-Connecting-Ip and " +
	"X-Forwarded-Proto are ignored: a request's client IP is the address it connected from, and it is HTTPS " +
	"only over the server's own TLS. Behind a reverse proxy every client then shares the proxy's IP for rate " +
	"limits; set GITSTACK_TRUSTED_PROXIES to the proxy's addresses (CIDRs, private for a proxy on the same " +
	"host or network, cloudflare)"

// UnsetWithSecretWarning is UnsetWarning when
// GITSTACK_CLOUDFLARE_ORIGIN_SECRET is set: a request that carries the
// secret is read as before, the others are not.
const UnsetWithSecretWarning = "GITSTACK_TRUSTED_PROXIES is not set, so requests without the Cloudflare origin " +
	"secret have X-Forwarded-For and X-Forwarded-Proto ignored: their client IP is the address they connected " +
	"from. If a proxy other than your Cloudflare forwards requests, set GITSTACK_TRUSTED_PROXIES to its " +
	"addresses (CIDRs, private, cloudflare)"

// Proxies is GITSTACK_TRUSTED_PROXIES: the proxies whose forwarding
// headers the server reads, and GITSTACK_CLOUDFLARE_ORIGIN_SECRET, which
// marks a request that came through the operator's Cloudflare. The zero
// value is both settings unset: no peer is a proxy, so the forwarding
// headers are never read. ParseProxies and WithOriginSecret make one that
// is set.
type Proxies struct {
	entries  []string
	prefixes []netip.Prefix
	origin   OriginSecret
	// publicHTTPS is GITSTACK_PUBLIC_URL starting https://: browsers reach
	// the server only through it, so every request counts as secure
	// (WithPublicHTTPS).
	publicHTTPS bool
	// railway is the server running on Railway, whose edge overwrites
	// X-Real-IP with the address it received the request from
	// (WithRailway).
	railway bool
}

// OriginHeader is the request header the operator's Cloudflare sets to
// GITSTACK_CLOUDFLARE_ORIGIN_SECRET, with a Request Header Transform
// Rule. StripOriginSecret takes it off every request before anything else
// sees it.
const OriginHeader = "X-GitStack-Origin-Secret"

// MinOriginSecretLen is the shortest value
// GITSTACK_CLOUDFLARE_ORIGIN_SECRET takes; `openssl rand -hex 32` makes
// 64 characters.
const MinOriginSecretLen = 32

// OriginSecret is GITSTACK_CLOUDFLARE_ORIGIN_SECRET: one value, or two
// while it is rotated, either of which matches. Only each value's SHA-256
// is kept, so nothing that prints a Config or a Proxies can show the
// secret. The zero value is the setting unset.
type OriginSecret struct {
	digests [][sha256.Size]byte
}

// ParseOriginSecret reads GITSTACK_CLOUDFLARE_ORIGIN_SECRET's
// comma-separated values. Blank values are skipped; with none left the
// setting is unset. A value shorter than MinOriginSecretLen, one with a
// space or a character outside printable ASCII, or more than two values
// is an error. Errors never quote a value.
func ParseOriginSecret(values []string) (OriginSecret, error) {
	var s OriginSecret
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		n := len(s.digests) + 1
		if len(v) < MinOriginSecretLen {
			return OriginSecret{}, fmt.Errorf("value %d is shorter than %d characters (make one with: openssl rand -hex 32)", n, MinOriginSecretLen)
		}
		for i := 0; i < len(v); i++ {
			if v[i] <= ' ' || v[i] > '~' {
				return OriginSecret{}, fmt.Errorf("value %d has a space or a character outside printable ASCII", n)
			}
		}
		s.digests = append(s.digests, sha256.Sum256([]byte(v)))
	}
	if len(s.digests) > 2 {
		return OriginSecret{}, fmt.Errorf("%d values: set one, or two while rotating", len(s.digests))
	}
	return s, nil
}

// Set reports whether GITSTACK_CLOUDFLARE_ORIGIN_SECRET has a value.
func (s OriginSecret) Set() bool { return len(s.digests) > 0 }

// Values is how many values the setting holds: 0, 1, or 2 while rotating.
func (s OriginSecret) Values() int { return len(s.digests) }

// matches compares digest with every value in constant time, so neither
// the answer's timing nor which value matched shows how close a guess was.
func (s OriginSecret) matches(digest [sha256.Size]byte) bool {
	match := 0
	for _, d := range s.digests {
		match |= subtle.ConstantTimeCompare(d[:], digest[:])
	}
	return match == 1
}

// WithOriginSecret is p with GITSTACK_CLOUDFLARE_ORIGIN_SECRET set to s.
func (p Proxies) WithOriginSecret(s OriginSecret) Proxies {
	p.origin = s
	return p
}

// WithPublicHTTPS is p for a server whose public URL (GITSTACK_PUBLIC_URL)
// is https or not. With https, Secure is true for every request: people
// reach the server only at that URL, so its cookies carry Secure and the
// URLs it builds say https, whether or not the proxy in front can be
// trusted to say so (an unset or mismatched origin secret no longer
// strips Secure from session cookies). Only a server reached over http
// at its public URL, a local one, reads the scheme off the request.
func (p Proxies) WithPublicHTTPS(https bool) Proxies {
	p.publicHTTPS = https
	return p
}

// WithRailway is p for a server running on Railway or not. Railway
// publishes no addresses for its edge, so GITSTACK_TRUSTED_PROXIES cannot
// list it, but its edge overwrites X-Real-IP with the address it received
// the request from: on Railway, RateKey keys a request relayed by a proxy
// the server does not trust by that header.
func (p Proxies) WithRailway(on bool) Proxies {
	p.railway = on
	return p
}

// OriginSecret is p's GITSTACK_CLOUDFLARE_ORIGIN_SECRET.
func (p Proxies) OriginSecret() OriginSecret { return p.origin }

// Warning is what the server logs at start, and check-config reports,
// about the settings: empty once GITSTACK_TRUSTED_PROXIES is set.
func (p Proxies) Warning() string {
	switch {
	case p.Set():
		return ""
	case p.origin.Set():
		return UnsetWithSecretWarning
	default:
		return UnsetWarning
	}
}

// ParseProxies reads GITSTACK_TRUSTED_PROXIES's entries: CIDRs, single
// addresses, and the keywords private (RFC 1918, IPv6 unique local,
// loopback, link-local, carrier-grade NAT) and cloudflare (Cloudflare's
// edge ranges). Blank entries are skipped; with none left the setting is
// unset.
func ParseProxies(entries []string) (Proxies, error) {
	var p Proxies
	for _, e := range entries {
		e = strings.ToLower(strings.TrimSpace(e))
		switch e {
		case "":
			continue
		case "private":
			p.prefixes = append(p.prefixes, private...)
		case "cloudflare":
			p.prefixes = append(p.prefixes, cloudflare...)
		default:
			prefix, err := parsePrefix(e)
			if err != nil {
				return Proxies{}, fmt.Errorf("%q is not a CIDR, an IP address, private or cloudflare", e)
			}
			e = prefix.String()
			p.prefixes = append(p.prefixes, prefix)
		}
		p.entries = append(p.entries, e)
	}
	return p, nil
}

// parsePrefix reads a CIDR, masked to its network, or a single address as
// a prefix of its full length.
func parsePrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("an address with a zone")
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// Set reports whether GITSTACK_TRUSTED_PROXIES lists any proxy.
func (p Proxies) Set() bool { return len(p.prefixes) > 0 }

// Entries is the setting as the server reads it: keywords, and CIDRs
// masked to their networks.
func (p Proxies) Entries() []string { return p.entries }

// installed is the Proxies From and Secure use; nil is both settings
// unset.
var installed atomic.Pointer[Proxies]

// Use makes p the Proxies From and Secure use, and returns a function that
// puts the previous one back. The server calls it once at start, before it
// listens; tests call it around a case.
func Use(p Proxies) (restore func()) {
	prev := installed.Swap(&p)
	return func() { installed.CompareAndSwap(&p, prev) }
}

// Current is the Proxies From and Secure use (Use).
func Current() Proxies {
	if p := installed.Load(); p != nil {
		return *p
	}
	return Proxies{}
}

// Headers are the forwarding headers From, Secure and RateKey read, which
// Admin > Server > Client IP shows: X-Real-IP is the one RateKey reads on
// Railway.
var Headers = []string{"X-Forwarded-For", "Cf-Connecting-Ip", "X-Forwarded-Proto", "X-Real-IP"}

// From returns r's client IP under the Proxies the server uses (Use).
func From(r *http.Request) string { return Current().From(r) }

// Secure reports whether r reached the server's proxies, or the server,
// over HTTPS, under the Proxies the server uses (Use).
func Secure(r *http.Request) bool { return Current().Secure(r) }

// From returns r's client IP.
//
// Set, the walk starts at the peer: a peer that is not listed is the
// client, and nothing it sent is read. From a listed peer it walks
// X-Forwarded-For from the right past listed hops and returns the first
// address that isn't one. After a listed Cloudflare hop Cf-Connecting-Ip
// names the client: Cloudflare sets it itself, overwriting any value the
// client sent. An entry that is not an address ends the walk at the
// listed hop to its right, which is the closest address known to be real,
// so made-up text never becomes a rate limit key.
//
// Unset, no peer is a proxy: the client is the peer, the remote address
// without its port, and no forwarding header is read.
//
// With GITSTACK_CLOUDFLARE_ORIGIN_SECRET set, Cf-Connecting-Ip is read
// only from a request that carries the secret, and then before anything
// else, whatever proxies relayed it. A request without it is walked by the
// rules above with no Cloudflare hop read.
func (p Proxies) From(r *http.Request) string {
	readCF := true
	if p.origin.Set() {
		if p.OriginMatch(r) == OriginMatched {
			if ip, ok := cfConnectingIP(r); ok {
				return ip
			}
		}
		readCF = false
	}
	peer := peerAddr(r)
	if !p.Set() {
		return peer
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil || !p.trusts(addr) {
		return peer
	}
	closest := addr
	hops := forwardedFor(r)
	for i := len(hops); i >= 0; i-- {
		if i < len(hops) {
			hop, err := netip.ParseAddr(hops[i])
			if err != nil {
				return closest.String()
			}
			closest = hop.Unmap()
			if !p.trusts(closest) {
				return closest.String()
			}
		}
		if readCF && inCloudflare(closest) {
			if ip, ok := cfConnectingIP(r); ok {
				return ip
			}
		}
	}
	// Every hop was a listed proxy: the leftmost is the closest to the
	// client.
	return closest.String()
}

// Secure reports whether r came over HTTPS: always, on a server whose
// public URL is https (WithPublicHTTPS); else TLS to the server itself, or
// X-Forwarded-Proto: https from a proxy that terminated it. The header is
// read only from a listed peer, or on a request that carries the origin
// secret, which came through the operator's Cloudflare and so through
// proxies that set the header themselves. Unset, with no secret, only the
// server's own TLS counts.
func (p Proxies) Secure(r *http.Request) bool {
	if r.TLS != nil || p.publicHTTPS {
		return true
	}
	if !p.TrustsPeer(r) && p.OriginMatch(r) != OriginMatched {
		return false
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// Key is the rate limit key for a client IP from From: the address for
// IPv4, and its /64 for IPv6, since an IPv6 client is usually handed a
// whole /64 and can send from any address in it. A string that is not an
// address is its own key.
func Key(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is6() || addr.Is4In6() {
		return ip
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return prefix.String()
}

// RateKey is r's key for per-IP rate limits and per-client caps: the
// Key of its client IP (From), except on Railway for a request relayed by
// a proxy the server does not trust, on the server's own network. Such a
// request's client IP is Railway's edge address, which every visitor
// shares, so one busy visitor would spend everyone's budget and lock the
// site's sign-in out for all. On Railway it is keyed by X-Real-IP instead,
// because Railway's edge overwrites that header with the address it
// received the request from, so a client cannot choose it. X-Forwarded-For
// is never read for the key. Elsewhere everyone behind an untrusted proxy
// shares one bucket until GITSTACK_TRUSTED_PROXIES lists it: off Railway a
// private peer can be a client on the server's own network (a tailnet, a
// container gateway) that wrote the header itself. The key is used for
// nothing but limits: logs, device records and the request's client IP
// stay From's. ProxyWatch counts the untrusted requests, and the server
// logs them.
func (p Proxies) RateKey(r *http.Request) string {
	if ip, ok := p.railwayReport(r); ok {
		return Key(ip)
	}
	return Key(p.From(r))
}

// RateKey is Proxies.RateKey under the Proxies the server uses (Use).
func RateKey(r *http.Request) string { return Current().RateKey(r) }

// ViaTrustedProxy reports whether r came through a proxy the server trusts:
// a peer GITSTACK_TRUSTED_PROXIES lists, or a request that carries the
// Cloudflare origin secret. Only then does the server read the client's
// address from the forwarding headers.
func (p Proxies) ViaTrustedProxy(r *http.Request) bool {
	return p.TrustsPeer(r) || p.OriginMatch(r) == OriginMatched
}

// relayedByUntrusted reports whether r was relayed by a proxy the server
// does not trust: r's peer is on a private network (private), it is not
// trusted (ViaTrustedProxy), and the rightmost X-Forwarded-For entry is
// an address.
func (p Proxies) relayedByUntrusted(r *http.Request) bool {
	if p.ViaTrustedProxy(r) || !privatePeer(r) {
		return false
	}
	hops := forwardedFor(r)
	if len(hops) == 0 {
		return false
	}
	_, err := netip.ParseAddr(hops[len(hops)-1])
	return err == nil
}

// railwayReport is the address Railway's edge reported for r in
// X-Real-IP: only on Railway (WithRailway), from a private peer, on a
// request that did not come through a trusted proxy (ViaTrustedProxy), and
// when the header holds exactly one value that is an address.
func (p Proxies) railwayReport(r *http.Request) (string, bool) {
	if !p.railway || p.ViaTrustedProxy(r) || !privatePeer(r) {
		return "", false
	}
	values := r.Header.Values("X-Real-IP")
	if len(values) != 1 {
		return "", false
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(values[0]))
	if err != nil {
		return "", false
	}
	return ip.Unmap().WithZone("").String(), true
}

// privatePeer reports whether r's peer is on a private network (private).
func privatePeer(r *http.Request) bool {
	peer, err := netip.ParseAddr(peerAddr(r))
	return err == nil && inPrivate(peer.WithZone(""))
}

func inPrivate(a netip.Addr) bool {
	for _, prefix := range private {
		if prefix.Contains(a) {
			return true
		}
	}
	return false
}

func (p Proxies) trusts(a netip.Addr) bool {
	// Contains never matches an address with a zone, which a link-local
	// peer's has.
	a = a.WithZone("")
	for _, prefix := range p.prefixes {
		if prefix.Contains(a) {
			return true
		}
	}
	return false
}

// TrustsPeer reports whether r's peer (its remote address) is a listed
// proxy. Always false when the setting is unset.
func (p Proxies) TrustsPeer(r *http.Request) bool {
	addr, err := netip.ParseAddr(peerAddr(r))
	return err == nil && p.trusts(addr)
}

// peerAddr is r's remote address without its port, an IPv4-mapped
// address as IPv4. A remote address that is not an IP (a unix socket's)
// is returned as it is: it comes from the listener, never the client.
func peerAddr(r *http.Request) string {
	host := remoteHost(r)
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	return addr.Unmap().String()
}

// cfConnectingIP is the address in r's Cf-Connecting-Ip, when it holds one.
func cfConnectingIP(r *http.Request) (string, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip")))
	if err != nil {
		return "", false
	}
	return ip.Unmap().String(), true
}

// OriginMatch is what a request's OriginHeader says against
// GITSTACK_CLOUDFLARE_ORIGIN_SECRET.
type OriginMatch int

const (
	// OriginUnset: the setting is unset, so the header is not read.
	OriginUnset OriginMatch = iota
	// OriginNotSent: the request has no OriginHeader.
	OriginNotSent
	// OriginWrong: the header matches no value of the setting, or the
	// request repeats it.
	OriginWrong
	// OriginMatched: the header matches a value of the setting, so the
	// request came through the operator's Cloudflare.
	OriginMatched
)

// OriginMatch reports how r's OriginHeader compares with p's
// GITSTACK_CLOUDFLARE_ORIGIN_SECRET.
func (p Proxies) OriginMatch(r *http.Request) OriginMatch {
	if !p.origin.Set() {
		return OriginUnset
	}
	sent := presentedSecret(r)
	switch {
	case !sent.sent:
		return OriginNotSent
	case sent.one && p.origin.matches(sent.digest):
		return OriginMatched
	default:
		return OriginWrong
	}
}

// presented is what a request sent in OriginHeader, kept as a digest.
type presented struct {
	sent bool
	// one is whether exactly one value was sent; Cloudflare's rule sets
	// one, so more never match.
	one    bool
	digest [sha256.Size]byte
}

type presentedKey struct{}

func presentOf(values []string) presented {
	if len(values) == 0 {
		return presented{}
	}
	p := presented{sent: true, one: len(values) == 1}
	if p.one {
		p.digest = sha256.Sum256([]byte(values[0]))
	}
	return p
}

// presentedSecret is what r sent in OriginHeader: what StripOriginSecret
// kept, or the header itself on a request that did not pass through it.
func presentedSecret(r *http.Request) presented {
	if p, ok := r.Context().Value(presentedKey{}).(presented); ok {
		return p
	}
	return presentOf(r.Header.Values(OriginHeader))
}

// StripOriginSecret takes OriginHeader off every request, keeping only its
// digest for From, so no handler, log line, error report or proxied
// request (the analytics proxy forwards request headers) can carry the
// secret. It runs first, before anything else reads the request.
func StripOriginSecret(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(OriginHeader)
		if len(values) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		ctx := context.WithValue(r.Context(), presentedKey{}, presentOf(values))
		r = r.WithContext(ctx)
		r.Header = r.Header.Clone()
		r.Header.Del(OriginHeader)
		next.ServeHTTP(w, r)
	})
}

// forwardedFor is every X-Forwarded-For entry in order, across repeated
// headers, with ports and IPv6 brackets stripped.
func forwardedFor(r *http.Request) []string {
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, hop := range strings.Split(v, ",") {
			hop = strings.TrimSpace(hop)
			if hop == "" {
				continue
			}
			if host, _, err := net.SplitHostPort(hop); err == nil {
				hop = host
			}
			hops = append(hops, strings.Trim(hop, "[]"))
		}
	}
	return hops
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func inCloudflare(a netip.Addr) bool {
	for _, p := range cloudflare {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
