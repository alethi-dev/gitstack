package server

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleAdminClientIP keeps the old /admin/client-ip link working: the
// page is now the Client IP section of /admin/server.
func (s *Server) handleAdminClientIP(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	http.Redirect(w, r, adminServerPath+"#client-ip", http.StatusFound)
}

// adminServerClientIP is the Server page's Client IP section: the request
// that loaded the page as it arrived (the peer and the forwarding headers)
// and what the server reads from it under GITSTACK_TRUSTED_PROXIES. Read
// only; the origin secret and its header's value are never shown.
func adminServerClientIP(r *http.Request, proxies clientip.Proxies) views.AdminServerClientIP {
	origin := proxies.OriginSecret()
	ip := proxies.From(r)
	d := views.AdminServerClientIP{
		IP:           ip,
		Source:       adminClientIPSource(r, ip),
		RateKey:      clientip.Key(ip),
		HTTPS:        yesNo(proxies.Secure(r)),
		Peer:         r.RemoteAddr,
		PeerTrusted:  "unset",
		OriginSecret: originSecretSetting(origin),
		OriginMatch:  originSecretMatch(proxies.OriginMatch(r)),
	}
	if proxies.Set() {
		d.Proxies = proxies.Entries()
		d.PeerTrusted = yesNo(proxies.TrustsPeer(r))
	} else {
		d.Warning = "Forwarding headers are ignored, so behind a proxy every client shares the proxy's address."
		if origin.Set() {
			d.Warning = "Requests without the Cloudflare origin secret have their forwarding headers ignored."
		}
	}
	for _, h := range clientip.Headers {
		value := strings.Join(r.Header.Values(h), ", ")
		if value == "" {
			value = "not sent"
		}
		d.Headers = append(d.Headers, views.AdminClientIPRow{Key: strings.ToLower(h), Label: h, Value: value})
	}
	return d
}

// adminClientIPSource names the header the client IP came from: the
// Cf-Connecting-Ip header or an X-Forwarded-For hop, "" when it is the
// connection's own peer address.
func adminClientIPSource(r *http.Request, ip string) string {
	same := func(s string) bool {
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		return err == nil && a.Unmap().String() == ip || strings.TrimSpace(s) == ip
	}
	if v := r.Header.Get("Cf-Connecting-Ip"); v != "" && same(v) {
		return "Cf-Connecting-Ip"
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	for _, line := range r.Header.Values("X-Forwarded-For") {
		for _, hop := range strings.Split(line, ",") {
			if same(hop) && !same(host) {
				return "X-Forwarded-For"
			}
		}
	}
	return ""
}

// originSecretSetting is GITSTACK_CLOUDFLARE_ORIGIN_SECRET as the page
// shows it: whether it is set, and how many values while it is rotated.
// Never a value.
func originSecretSetting(s clientip.OriginSecret) string {
	switch n := s.Values(); n {
	case 0:
		return "unset"
	case 1:
		return "set"
	default:
		return fmt.Sprintf("set, %d values", n)
	}
}

// originSecretMatch is whether this request's origin secret header
// matched. Never its value.
func originSecretMatch(m clientip.OriginMatch) string {
	switch m {
	case clientip.OriginMatched:
		return "yes"
	case clientip.OriginWrong:
		return "no"
	case clientip.OriginNotSent:
		return "not sent"
	default:
		return "unset"
	}
}
