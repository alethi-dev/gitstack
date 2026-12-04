package clientip

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// MisconfiguredAfter is how many requests a proxy the server does not
// trust must relay, with not one through a trusted proxy, before the
// server calls its proxy settings wrong (ProxyWatch.Misconfigured): a few
// requests alone are more likely a scanner calling the platform's address
// directly than the whole site's traffic.
const MisconfiguredAfter = 20

// misconfiguredLogEvery spaces the error Watch logs while the settings
// stay wrong.
const misconfiguredLogEvery = 10 * time.Minute

// ProxyWatch counts, since the server started, the requests relayed by a
// proxy it trusts and those relayed by a proxy on its own network that it
// does not (on Railway RateKey keys the latter by the address Railway's
// edge reports; elsewhere they share one key). A client that
// connects directly is neither. The zero value is ready.
type ProxyWatch struct {
	trusted, untrusted atomic.Uint64
	lastLog            atomic.Int64
}

// Watched is the server's ProxyWatch, which Watch feeds.
var Watched = &ProxyWatch{}

func (w *ProxyWatch) observe(p Proxies, r *http.Request) {
	switch {
	case p.ViaTrustedProxy(r):
		w.trusted.Add(1)
	default:
		if p.relayedByUntrusted(r) {
			w.untrusted.Add(1)
		}
	}
}

// Counts is how many requests came through a trusted proxy and through an
// untrusted one.
func (w *ProxyWatch) Counts() (trusted, untrusted uint64) {
	return w.trusted.Load(), w.untrusted.Load()
}

// Misconfigured reports whether a proxy relays the server's traffic and
// none of it can be trusted: MisconfiguredAfter or more untrusted requests
// and no trusted one. Then every client IP the server records is the
// proxy's, and the per-IP limits are shared by many visitors (RateKey).
func (w *ProxyWatch) Misconfigured() bool {
	trusted, untrusted := w.Counts()
	return trusted == 0 && untrusted >= MisconfiguredAfter
}

// MisconfiguredMessage is what the log and Admin > Overview say while
// Misconfigured.
const MisconfiguredMessage = "Requests reach the server through a proxy it does not trust, so every client IP it records is the proxy's, and its per-IP limits are shared by many visitors (on Railway, keyed by the address Railway's edge reports). " +
	"Set GITSTACK_CLOUDFLARE_ORIGIN_SECRET and the Cloudflare rule that sends it, or list the proxy in GITSTACK_TRUSTED_PROXIES."

// Watch counts every request in Watched under the Proxies the server
// uses, and logs an error at most every misconfiguredLogEvery while
// Misconfigured. It runs after StripOriginSecret, which keeps the secret's
// digest for it.
func Watch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Watched.observe(Current(), r)
		if Watched.Misconfigured() {
			now := time.Now().UnixNano()
			last := Watched.lastLog.Load()
			if now-last >= int64(misconfiguredLogEvery) && Watched.lastLog.CompareAndSwap(last, now) {
				_, untrusted := Watched.Counts()
				log.ErrorContext(r.Context(), MisconfiguredMessage, "untrusted_requests", untrusted, "peer", peerAddr(r))
			}
		}
		next.ServeHTTP(w, r)
	})
}
