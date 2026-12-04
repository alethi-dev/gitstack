package clientip

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestUnsetIgnoresForwardingHeaders covers GITSTACK_TRUSTED_PROXIES unset:
// no peer is a proxy, so the client is always the peer, whatever
// X-Forwarded-For and Cf-Connecting-Ip say. Before, each of these
// requests was attributed to an address its headers named, so a client
// reaching the server directly picked the IP it was rate limited under.
func TestUnsetIgnoresForwardingHeaders(t *testing.T) {
	cases := []struct {
		name   string
		xff    []string
		cfIP   string
		remote string
		want   string
	}{
		{name: "no headers: the peer", remote: "198.51.100.4:51234", want: "198.51.100.4"},
		{name: "a forged entry", remote: "198.51.100.4:51234", xff: []string{"203.0.113.9"}, want: "198.51.100.4"},
		{name: "posing as Cloudflare", remote: "198.51.100.4:51234", xff: []string{"203.0.113.9, 172.70.94.180"}, cfIP: "203.0.113.9", want: "198.51.100.4"},
		{name: "a Cloudflare peer is not believed either", remote: "172.70.94.180:443", xff: []string{"203.0.113.9"}, cfIP: "203.0.113.9", want: "172.70.94.180"},
		{name: "a private peer is not a proxy", remote: "10.0.0.2:51234", xff: []string{"203.0.113.9"}, want: "10.0.0.2"},
		{name: "an entry that is not an address", remote: "198.51.100.4:51234", xff: []string{"rotate-me-1"}, want: "198.51.100.4"},
		{name: "IPv6 peer", remote: "[2001:db8::1]:443", xff: []string{"203.0.113.9"}, want: "2001:db8::1"},
		{name: "IPv4-mapped peer", remote: "[::ffff:198.51.100.4]:443", want: "198.51.100.4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := request(tc.remote, tc.xff, tc.cfIP)
			if got := (Proxies{}).From(r); got != tc.want {
				t.Errorf("Proxies{}.From = %q, want %q", got, tc.want)
			}
			if got := From(r); got != tc.want {
				t.Errorf("From with nothing installed = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseProxies(t *testing.T) {
	cases := []struct {
		name    string
		entries []string
		want    []string
		wantErr string
	}{
		{name: "unset", entries: nil, want: nil},
		{name: "keywords", entries: []string{"private", "cloudflare"}, want: []string{"private", "cloudflare"}},
		{name: "keywords any case, spaces trimmed", entries: []string{" Private ", "CLOUDFLARE"}, want: []string{"private", "cloudflare"}},
		{name: "CIDRs are masked", entries: []string{"203.0.113.7/24", "2001:db8::1/48"}, want: []string{"203.0.113.0/24", "2001:db8::/48"}},
		{name: "a bare address is one host", entries: []string{"198.51.100.4", "2001:db8::1"}, want: []string{"198.51.100.4/32", "2001:db8::1/128"}},
		{name: "empty entries skipped", entries: []string{"", " ", "private"}, want: []string{"private"}},
		{name: "not an address", entries: []string{"private", "railway"}, wantErr: `"railway" is not a CIDR, an IP address, private or cloudflare`},
		{name: "an address with a zone", entries: []string{"fe80::1%eth0"}, wantErr: `"fe80::1%eth0" is not a CIDR, an IP address, private or cloudflare`},
		{name: "bad CIDR", entries: []string{"10.0.0.0/33"}, wantErr: `"10.0.0.0/33" is not a CIDR, an IP address, private or cloudflare`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseProxies(tc.entries)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Entries(); !slices.Equal(got, tc.want) {
				t.Errorf("Entries = %q, want %q", got, tc.want)
			}
			if p.Set() != (len(tc.want) > 0) {
				t.Errorf("Set = %v with entries %q", p.Set(), tc.want)
			}
		})
	}
}

// TestProxiesFrom covers GITSTACK_TRUSTED_PROXIES set: only a listed peer's
// forwarding headers are read, and only past listed hops.
func TestProxiesFrom(t *testing.T) {
	railway := mustProxies(t, "100.64.0.0/10", "cloudflare")
	private := mustProxies(t, "private")
	cases := []struct {
		name    string
		proxies Proxies
		remote  string
		xff     []string
		cfIP    string
		want    string
	}{
		{
			name:    "direct: the peer, its headers ignored",
			proxies: railway,
			remote:  "198.51.100.4:51234",
			xff:     []string{"203.0.113.9"},
			cfIP:    "203.0.113.10",
			want:    "198.51.100.4",
		},
		{
			name:    "direct, posing as Cloudflare: the peer",
			proxies: railway,
			remote:  "198.51.100.4:51234",
			xff:     []string{"203.0.113.9, 172.70.94.180"},
			cfIP:    "203.0.113.9",
			want:    "198.51.100.4",
		},
		{
			name:    "direct from a private address the setting does not list: the peer",
			proxies: railway,
			remote:  "10.0.0.2:51234",
			xff:     []string{"203.0.113.9"},
			want:    "10.0.0.2",
		},
		{
			name:    "proxied: the entry the listed proxy appended",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"198.51.100.4"},
			want:    "198.51.100.4",
		},
		{
			name:    "proxied, client prepends a fake entry",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"203.0.113.9, 198.51.100.4"},
			want:    "198.51.100.4",
		},
		{
			name:    "proxied, fake Cf-Connecting-Ip ignored without a Cloudflare hop",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"198.51.100.4"},
			cfIP:    "203.0.113.10",
			want:    "198.51.100.4",
		},
		{
			name:    "proxied, every hop listed: the leftmost",
			proxies: private,
			remote:  "127.0.0.1:51234",
			xff:     []string{"192.168.1.5, 10.0.0.2"},
			want:    "192.168.1.5",
		},
		{
			name:    "proxied with no header: the peer",
			proxies: private,
			remote:  "10.0.0.2:51234",
			want:    "10.0.0.2",
		},
		{
			name:    "Cloudflare through Railway: Cf-Connecting-Ip",
			proxies: railway,
			remote:  "100.64.0.7:51234",
			xff:     []string{"203.0.113.9, 198.51.100.4, 172.70.94.180"},
			cfIP:    "198.51.100.4",
			want:    "198.51.100.4",
		},
		{
			name:    "Cloudflare without Cf-Connecting-Ip: the entry the edge appended",
			proxies: railway,
			remote:  "100.64.0.7:51234",
			xff:     []string{"203.0.113.9, 198.51.100.4, 162.159.122.17"},
			want:    "198.51.100.4",
		},
		{
			name:    "Cloudflare connecting directly: Cf-Connecting-Ip",
			proxies: mustProxies(t, "cloudflare"),
			remote:  "172.70.94.180:443",
			xff:     []string{"198.51.100.4"},
			cfIP:    "198.51.100.4",
			want:    "198.51.100.4",
		},
		{
			name:    "Cloudflare not listed: its edge is the client",
			proxies: mustProxies(t, "100.64.0.0/10"),
			remote:  "100.64.0.7:51234",
			xff:     []string{"198.51.100.4, 172.70.94.180"},
			cfIP:    "198.51.100.4",
			want:    "172.70.94.180",
		},
		{
			name:    "spoofed through Railway's edge: the entry the edge appended",
			proxies: railway,
			remote:  "100.64.0.7:51234",
			xff:     []string{"203.0.113.9, 198.51.100.4"},
			cfIP:    "203.0.113.10",
			want:    "198.51.100.4",
		},
		{
			name:    "IPv6 peer",
			proxies: railway,
			remote:  "[2001:db8::1]:51234",
			xff:     []string{"203.0.113.9"},
			want:    "2001:db8::1",
		},
		{
			name:    "link-local peer with a zone",
			proxies: private,
			remote:  "[fe80::1%eth0]:51234",
			xff:     []string{"198.51.100.4"},
			want:    "198.51.100.4",
		},
		{
			name:    "IPv4-mapped peer",
			proxies: private,
			remote:  "[::ffff:10.0.0.2]:51234",
			xff:     []string{"198.51.100.4"},
			want:    "198.51.100.4",
		},
		{
			name:    "IPv6 hop with brackets and a port",
			proxies: railway,
			remote:  "100.64.0.7:51234",
			xff:     []string{"[2001:db8::1]:443, 2606:4700::6810:1"},
			want:    "2001:db8::1",
		},
		{
			name:    "X-Forwarded-For split across header lines: the proxy's line is read",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"203.0.113.9", "198.51.100.4"},
			want:    "198.51.100.4",
		},
		{
			// Text in place of an address would be a rate limit key the
			// client picks afresh each time; the walk stops at the listed
			// hop to its right instead.
			name:    "an entry that is not an address: the listed peer",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"rotate-me-1"},
			want:    "10.0.0.2",
		},
		{
			name:    "an entry that is not an address past a listed hop: that hop",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"203.0.113.9, rotate-me-1, 10.0.0.3"},
			want:    "10.0.0.3",
		},
		{
			name:    "an entry that is not an address left of the client: ignored",
			proxies: private,
			remote:  "10.0.0.2:51234",
			xff:     []string{"rotate-me-1, 198.51.100.4"},
			want:    "198.51.100.4",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := request(tc.remote, tc.xff, tc.cfIP)
			if got := tc.proxies.From(r); got != tc.want {
				t.Errorf("From = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUse(t *testing.T) {
	r := request("198.51.100.99:1234", []string{"198.51.100.4"}, "")
	restore := Use(mustProxies(t, "private"))
	if got := From(r); got != "198.51.100.99" {
		t.Errorf("From after Use = %q, want the unlisted peer", got)
	}
	if got := Current().Entries(); !slices.Equal(got, []string{"private"}) {
		t.Errorf("Current after Use = %q, want private", got)
	}
	restore()
	if Current().Set() {
		t.Error("Current after restore is set, want unset")
	}
	if got := From(r); got != "198.51.100.99" {
		t.Errorf("From after restore = %q, want the peer (the unset rule)", got)
	}
}

func TestSecure(t *testing.T) {
	private := mustProxies(t, "private")
	cases := []struct {
		name    string
		proxies Proxies
		remote  string
		proto   string
		tls     bool
		want    bool
	}{
		{name: "unset: TLS", tls: true, want: true},
		{name: "unset: header ignored", remote: "198.51.100.4:1", proto: "https", want: false},
		{name: "unset: header from a private peer ignored", remote: "10.0.0.2:1", proto: "https", want: false},
		{name: "unset: http", remote: "198.51.100.4:1", proto: "http", want: false},
		{name: "unset: no header", remote: "198.51.100.4:1", want: false},
		{name: "set: TLS", proxies: private, remote: "198.51.100.4:1", tls: true, want: true},
		{name: "set: header from a listed proxy", proxies: private, remote: "10.0.0.2:1", proto: "https", want: true},
		{name: "set: header any case", proxies: private, remote: "10.0.0.2:1", proto: "HTTPS", want: true},
		{name: "set: header from an unlisted peer", proxies: private, remote: "198.51.100.4:1", proto: "https", want: false},
		{name: "set: http from a listed proxy", proxies: private, remote: "10.0.0.2:1", proto: "http", want: false},
		// An https public URL makes every request secure: browsers reach
		// the server only through it, so a cookie must carry Secure and a
		// URL must say https even when no proxy's word can be read.
		{name: "https public URL, unset: no header", proxies: Proxies{}.WithPublicHTTPS(true), remote: "100.64.0.3:1", want: true},
		{name: "https public URL, unset: header says http", proxies: Proxies{}.WithPublicHTTPS(true), remote: "198.51.100.4:1", proto: "http", want: true},
		{name: "http public URL, unset: header ignored", proxies: Proxies{}.WithPublicHTTPS(false), remote: "198.51.100.4:1", proto: "https", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := request(tc.remote, nil, "")
			if tc.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if got := tc.proxies.Secure(r); got != tc.want {
				t.Errorf("Secure = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestKey(t *testing.T) {
	cases := map[string]string{
		"198.51.100.4":         "198.51.100.4",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2::ffff":   "2001:db8:1:2::/64",
		"::ffff:198.51.100.4":  "::ffff:198.51.100.4",
		"not-an-ip":            "not-an-ip",
		"":                     "",
		"fe80::1%eth0":         "fe80::/64",
	}
	for ip, want := range cases {
		if got := Key(ip); got != want {
			t.Errorf("Key(%q) = %q, want %q", ip, got, want)
		}
	}
}

func mustProxies(t *testing.T, entries ...string) Proxies {
	t.Helper()
	p, err := ParseProxies(entries)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func request(remote string, xff []string, cfIP string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	if remote != "" {
		r.RemoteAddr = remote
	}
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	if cfIP != "" {
		r.Header.Set("Cf-Connecting-Ip", cfIP)
	}
	return r
}

func TestTrustsPeer(t *testing.T) {
	private := mustProxies(t, "private")
	cases := []struct {
		name    string
		proxies Proxies
		remote  string
		want    bool
	}{
		{name: "unset trusts no peer by name", remote: "10.0.0.2:1", want: false},
		{name: "listed peer", proxies: private, remote: "10.0.0.2:1", want: true},
		{name: "unlisted peer", proxies: private, remote: "198.51.100.4:1", want: false},
		{name: "unparseable peer", proxies: private, remote: "pipe", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.proxies.TrustsPeer(request(tc.remote, nil, "")); got != tc.want {
				t.Errorf("TrustsPeer = %v, want %v", got, tc.want)
			}
		})
	}
}

const (
	secretA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	secretB = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func TestParseOriginSecret(t *testing.T) {
	cases := []struct {
		name    string
		values  []string
		want    int
		wantErr string
	}{
		{name: "unset", values: nil, want: 0},
		{name: "blank values are unset", values: []string{"", "  "}, want: 0},
		{name: "one value", values: []string{secretA}, want: 1},
		{name: "two values while rotating, spaces trimmed", values: []string{" " + secretA, secretB + " "}, want: 2},
		{name: "exactly the minimum", values: []string{secretA[:MinOriginSecretLen]}, want: 1},
		{name: "too short", values: []string{secretA[:MinOriginSecretLen-1]}, wantErr: "value 1 is shorter than 32 characters (make one with: openssl rand -hex 32)"},
		{name: "second value too short", values: []string{secretA, "x7Kq9"}, wantErr: "value 2 is shorter than 32 characters"},
		{name: "three values", values: []string{secretA, secretB, secretA}, wantErr: "3 values: set one, or two while rotating"},
		{name: "a space inside", values: []string{secretA[:20] + " " + secretA[20:]}, wantErr: "value 1 has a space or a character outside printable ASCII"},
		{name: "not ASCII", values: []string{secretA + "é"}, wantErr: "value 1 has a space or a character outside printable ASCII"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := ParseOriginSecret(tc.values)
			if tc.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				for _, v := range tc.values {
					if v = strings.TrimSpace(v); len(v) >= 4 && strings.Contains(err.Error(), v) {
						t.Fatalf("err %q quotes a value", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s.Values() != tc.want || s.Set() != (tc.want > 0) {
				t.Errorf("Values = %d, Set = %v; want %d", s.Values(), s.Set(), tc.want)
			}
		})
	}
}

// The secret is kept only as digests: printing the settings, the way a
// config dump or a debug log line would, never shows it.
func TestOriginSecretNeverPrinted(t *testing.T) {
	p := mustOrigin(t, mustProxies(t, "private"), secretA, secretB)
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(format, p)
		if strings.Contains(out, secretA) || strings.Contains(out, secretB) || strings.Contains(out, secretA[:16]) {
			t.Fatalf("%s of Proxies shows the secret: %s", format, out)
		}
	}
}

// joelProd is a real production request read off /admin/client-ip:
// Cloudflare, then Railway's CDN layer (Datacamp/CDN77), then Railway's
// edge, which connects from its internal range.
func joelProd(secret ...string) *http.Request {
	r := request("100.64.0.10:58934", []string{"172.71.22.168, 89.222.103.194"}, "76.253.190.88")
	r.Header.Set("X-Forwarded-Proto", "https")
	for _, s := range secret {
		r.Header.Add(OriginHeader, s)
	}
	return r
}

func TestOriginSecretFrom(t *testing.T) {
	unset := Proxies{}
	railway := mustProxies(t, "100.64.0.0/10", "cloudflare")
	withA := mustOrigin(t, unset, secretA)
	railwayWithA := mustOrigin(t, railway, secretA)
	rotating := mustOrigin(t, unset, secretA, secretB)

	// A client talking to the origin directly, posing as Cloudflare: its
	// own X-Forwarded-For names a Cloudflare edge, and it sends
	// Cf-Connecting-Ip.
	forged := func(secret ...string) *http.Request {
		r := request("198.51.100.4:51234", []string{"203.0.113.9, 172.70.94.180"}, "203.0.113.10")
		for _, s := range secret {
			r.Header.Add(OriginHeader, s)
		}
		return r
	}

	cases := []struct {
		name    string
		proxies Proxies
		r       *http.Request
		want    string
		match   OriginMatch
	}{
		{name: "prod, settings unset: Railway's edge, the peer", proxies: unset, r: joelProd(), want: "100.64.0.10", match: OriginUnset},
		{name: "prod, settings unset, header sent anyway: the peer", proxies: unset, r: joelProd(secretA), want: "100.64.0.10", match: OriginUnset},
		{name: "prod with the secret: Cf-Connecting-Ip", proxies: withA, r: joelProd(secretA), want: "76.253.190.88", match: OriginMatched},
		{name: "prod with the secret, proxies set: Cf-Connecting-Ip", proxies: railwayWithA, r: joelProd(secretA), want: "76.253.190.88", match: OriginMatched},
		{name: "prod without the secret: the peer", proxies: withA, r: joelProd(), want: "100.64.0.10", match: OriginNotSent},
		{name: "prod with a wrong secret: the peer", proxies: withA, r: joelProd(secretB), want: "100.64.0.10", match: OriginWrong},
		{name: "prod with the secret sent twice: the peer", proxies: withA, r: joelProd(secretA, secretA), want: "100.64.0.10", match: OriginWrong},
		{name: "prod with a prefix of the secret: the peer", proxies: withA, r: joelProd(secretA[:40]), want: "100.64.0.10", match: OriginWrong},
		{name: "prod without the secret, proxies set: the CDN hop", proxies: railwayWithA, r: joelProd(), want: "89.222.103.194", match: OriginNotSent},
		{name: "rotating: the old value matches", proxies: rotating, r: joelProd(secretA), want: "76.253.190.88", match: OriginMatched},
		{name: "rotating: the new value matches", proxies: rotating, r: joelProd(secretB), want: "76.253.190.88", match: OriginMatched},
		{name: "rotating: neither", proxies: rotating, r: joelProd(secretA[:63] + "0"), want: "100.64.0.10", match: OriginWrong},
		{name: "forged, settings unset: the peer", proxies: unset, r: forged(), want: "198.51.100.4", match: OriginUnset},
		{name: "forged, secret set: the peer", proxies: withA, r: forged(), want: "198.51.100.4", match: OriginNotSent},
		{name: "forged with a wrong secret: the peer", proxies: withA, r: forged(secretB), want: "198.51.100.4", match: OriginWrong},
		{name: "forged, secret and proxies set: the peer", proxies: railwayWithA, r: forged(), want: "198.51.100.4", match: OriginNotSent},
		{name: "matched without Cf-Connecting-Ip: the rules without it", proxies: withA, r: func() *http.Request {
			r := joelProd(secretA)
			r.Header.Del("Cf-Connecting-Ip")
			return r
		}(), want: "100.64.0.10", match: OriginMatched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.proxies.OriginMatch(tc.r); got != tc.match {
				t.Errorf("OriginMatch = %d, want %d", got, tc.match)
			}
			if got := tc.proxies.From(tc.r); got != tc.want {
				t.Errorf("From = %q, want %q", got, tc.want)
			}
			// X-Forwarded-Proto counts from a listed peer, or on a request
			// that carries the secret; every case here sends https.
			wantSecure := tc.proxies.TrustsPeer(tc.r) || tc.match == OriginMatched
			if got := tc.proxies.Secure(tc.r); got != wantSecure && tc.r.Header.Get("X-Forwarded-Proto") == "https" {
				t.Errorf("Secure = %v, want %v", got, wantSecure)
			}
		})
	}
}

// StripOriginSecret takes the header off before the handler runs, and
// From still sees what it said.
func TestStripOriginSecret(t *testing.T) {
	p := mustOrigin(t, Proxies{}, secretA)
	for _, tc := range []struct {
		name  string
		r     *http.Request
		want  string
		match OriginMatch
	}{
		{name: "matched", r: joelProd(secretA), want: "76.253.190.88", match: OriginMatched},
		{name: "wrong", r: joelProd(secretB), want: "100.64.0.10", match: OriginWrong},
		{name: "repeated", r: joelProd(secretA, secretA), want: "100.64.0.10", match: OriginWrong},
		{name: "not sent", r: joelProd(), want: "100.64.0.10", match: OriginNotSent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.r.Header.Values(OriginHeader)
			var ran bool
			StripOriginSecret(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ran = true
				if v := r.Header.Values(OriginHeader); len(v) != 0 {
					t.Errorf("handler sees %s: %q", OriginHeader, v)
				}
				if got := p.OriginMatch(r); got != tc.match {
					t.Errorf("OriginMatch = %d, want %d", got, tc.match)
				}
				if got := p.From(r); got != tc.want {
					t.Errorf("From = %q, want %q", got, tc.want)
				}
			})).ServeHTTP(httptest.NewRecorder(), tc.r)
			if !ran {
				t.Fatal("handler did not run")
			}
			if got := tc.r.Header.Values(OriginHeader); !slices.Equal(got, before) {
				t.Errorf("the caller's request changed: %q, was %q", got, before)
			}
		})
	}
}

func TestWarning(t *testing.T) {
	secret := mustOrigin(t, Proxies{}, secretA)
	for _, tc := range []struct {
		name    string
		proxies Proxies
		want    string
	}{
		{name: "both unset", proxies: Proxies{}, want: UnsetWarning},
		{name: "secret only", proxies: secret, want: UnsetWithSecretWarning},
		{name: "proxies set", proxies: mustProxies(t, "private"), want: ""},
		{name: "both set", proxies: mustOrigin(t, mustProxies(t, "private"), secretA), want: ""},
	} {
		if got := tc.proxies.Warning(); got != tc.want {
			t.Errorf("%s: Warning = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func mustOrigin(t *testing.T, p Proxies, values ...string) Proxies {
	t.Helper()
	s, err := ParseOriginSecret(values)
	if err != nil {
		t.Fatal(err)
	}
	return p.WithOriginSecret(s)
}

// TestRateKey: with no proxy trusted, a request is keyed by its client IP
// (From), the peer, so a private peer cannot pick its own key with
// X-Forwarded-For. On Railway only, a request from a private peer that the
// server does not trust is keyed by X-Real-IP, which Railway's edge
// overwrites, instead of the edge's address every visitor shares. A public
// peer is the client itself, and a trusted proxy's requests keep From's
// answer.
func TestRateKey(t *testing.T) {
	railway := Proxies{}.WithRailway(true)
	cases := []struct {
		name    string
		proxies Proxies
		remote  string
		xff     []string
		cfIP    string
		xRealIP string
		want    string
	}{
		{name: "unset: a private peer cannot pick its key", remote: "100.64.0.3:1", xff: []string{"203.0.113.9"}, want: "100.64.0.3"},
		{name: "unset: no X-Forwarded-For entry is read", remote: "10.0.0.2:1", xff: []string{"1.2.3.4, 203.0.113.9"}, want: "10.0.0.2"},
		{name: "unset: nor across repeated headers", remote: "10.0.0.2:1", xff: []string{"1.2.3.4", "172.70.94.180"}, want: "10.0.0.2"},
		{name: "unset: Cf-Connecting-Ip never read", remote: "10.0.0.2:1", xff: []string{"172.70.94.180"}, cfIP: "1.2.3.4", want: "10.0.0.2"},
		{name: "unset: X-Real-IP never read off Railway", remote: "10.0.0.2:1", xRealIP: "203.0.113.9", want: "10.0.0.2"},
		{name: "unset: a private peer with no report", remote: "10.0.0.2:1", want: "10.0.0.2"},
		{name: "unset: a public peer is the client", remote: "198.51.100.4:1", xff: []string{"203.0.113.9"}, want: "198.51.100.4"},
		{name: "set: a listed proxy", proxies: mustProxies(t, "private"), remote: "10.0.0.2:1", xff: []string{"203.0.113.9"}, want: "203.0.113.9"},
		{name: "set: an unlisted private peer", proxies: mustProxies(t, "192.168.0.0/16"), remote: "10.0.0.2:1", xff: []string{"203.0.113.9"}, want: "10.0.0.2"},
		{name: "secret matched", proxies: mustOrigin(t, Proxies{}, secretA), remote: "10.0.0.2:1", xff: []string{"172.70.94.180"}, cfIP: "203.0.113.7", want: "203.0.113.7"},
		{name: "railway: X-Real-IP from a private peer", proxies: railway, remote: "100.64.0.3:1", xff: []string{"1.2.3.4, 172.70.94.180"}, xRealIP: "203.0.113.9", want: "203.0.113.9"},
		{name: "railway: no X-Real-IP", proxies: railway, remote: "100.64.0.3:1", xff: []string{"203.0.113.9"}, want: "100.64.0.3"},
		{name: "railway: an X-Real-IP that is not an address", proxies: railway, remote: "100.64.0.3:1", xRealIP: "rotate-me", want: "100.64.0.3"},
		{name: "railway: an IPv6 X-Real-IP by its /64", proxies: railway, remote: "100.64.0.3:1", xRealIP: "2001:db8:1:2::9", want: "2001:db8:1:2::/64"},
		{name: "railway: a public peer is the client", proxies: railway, remote: "198.51.100.4:1", xRealIP: "203.0.113.9", want: "198.51.100.4"},
		{name: "railway: secret matched", proxies: mustOrigin(t, railway, secretA), remote: "100.64.0.3:1", xRealIP: "198.51.100.9", cfIP: "203.0.113.7", want: "203.0.113.7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := request(tc.remote, tc.xff, tc.cfIP)
			if tc.xRealIP != "" {
				r.Header.Set("X-Real-IP", tc.xRealIP)
			}
			if strings.HasSuffix(tc.name, "secret matched") {
				r.Header.Set(OriginHeader, secretA)
			}
			if got := tc.proxies.RateKey(r); got != tc.want {
				t.Errorf("RateKey = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestProxyWatch: requests relayed by a proxy the server does not trust
// are counted, and so are those through a trusted one; a client that
// connects directly is neither. Misconfigured is the state where a proxy
// relays the traffic and none of it can be trusted: enough untrusted
// requests and not one trusted.
func TestProxyWatch(t *testing.T) {
	var w ProxyWatch
	unset := Proxies{}
	for range MisconfiguredAfter - 1 {
		w.observe(unset, request("100.64.0.3:1", []string{"203.0.113.9"}, ""))
	}
	w.observe(unset, request("198.51.100.4:1", nil, ""))
	if w.Misconfigured() {
		t.Fatal("misconfigured before enough untrusted requests")
	}
	w.observe(unset, request("100.64.0.3:1", []string{"203.0.113.9"}, ""))
	if !w.Misconfigured() {
		t.Fatalf("not misconfigured after %d untrusted requests and no trusted one", MisconfiguredAfter)
	}
	trusted, untrusted := w.Counts()
	if trusted != 0 || untrusted != MisconfiguredAfter {
		t.Errorf("counts = %d trusted, %d untrusted", trusted, untrusted)
	}
	// One request through the proxy that is trusted shows the setup works:
	// the untrusted ones reached the server around it (a scanner calling
	// the platform's own address).
	w.observe(mustProxies(t, "private"), request("100.64.0.3:1", []string{"203.0.113.9"}, ""))
	if w.Misconfigured() {
		t.Error("misconfigured after a trusted request")
	}
}
