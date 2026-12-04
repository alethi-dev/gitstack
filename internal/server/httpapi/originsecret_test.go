package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

const testOriginSecret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// useOriginSecret installs GITSTACK_CLOUDFLARE_ORIGIN_SECRET, with
// GITSTACK_TRUSTED_PROXIES unset, as production runs it.
func useOriginSecret(t *testing.T) {
	t.Helper()
	s, err := clientip.ParseOriginSecret([]string{testOriginSecret})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(clientip.Proxies{}.WithOriginSecret(s)))
}

// prodRequest is a request the way production receives it: Cloudflare,
// then Railway's CDN layer, then Railway's edge.
func prodRequest(path, client, secret string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "100.64.0.10:58934"
	req.Header.Set("X-Forwarded-For", "172.71.22.168, 89.222.103.194")
	req.Header.Set("Cf-Connecting-Ip", client)
	req.Header.Set("X-Forwarded-Proto", "https")
	if secret != "" {
		req.Header.Set(clientip.OriginHeader, secret)
	}
	return req
}

// No handler sees the origin secret, so nothing it logs, renders or
// proxies onward (the analytics proxy forwards request headers) can carry
// it; From still knows the request matched.
func TestOriginSecretNeverReachesHandlers(t *testing.T) {
	useOriginSecret(t)
	srv := newTestServerWithSeed(t)
	var seen []string
	var ip string
	srv.Router().Get("/test-origin-secret", func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Values(clientip.OriginHeader)
		ip = clientip.From(r)
	})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, prodRequest("/test-origin-secret", "76.253.190.88", testOriginSecret))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if len(seen) != 0 {
		t.Errorf("the handler saw %s", clientip.OriginHeader)
	}
	if ip != "76.253.190.88" {
		t.Errorf("From = %q; want Cf-Connecting-Ip", ip)
	}
}

// In production every visitor reaches the server through the same few
// Railway addresses. With the origin secret each one keeps its own
// sign-in budget; without it they share the address they connect from.
func TestAuthRateLimitWithOriginSecret(t *testing.T) {
	useOriginSecret(t)
	srv := newTestServerWithSeed(t)
	start := func(client, secret string) int {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, prodRequest("/auth/github/start", client, secret))
		return w.Code
	}
	for i := 0; i < authBeginBurst; i++ {
		if code := start("76.253.190.88", testOriginSecret); code != http.StatusServiceUnavailable {
			t.Fatalf("request %d = %d; want 503 (oauth disabled)", i, code)
		}
	}
	if code := start("76.253.190.88", testOriginSecret); code != http.StatusTooManyRequests {
		t.Fatalf("the same visitor over budget = %d; want 429", code)
	}
	if code := start("198.51.100.4", testOriginSecret); code != http.StatusServiceUnavailable {
		t.Fatalf("another visitor through the same CDN hop = %d; want its own budget (503)", code)
	}
	// Without the secret no forwarding header is believed: a forger
	// naming a fresh address each time shares the budget of the address
	// it connects from (Railway's edge here).
	for i := 0; i < authBeginBurst; i++ {
		start("203.0.113.1", "")
	}
	if code := start("203.0.113.2", "wrong-secret-wrong-secret-wrong-secret"); code != http.StatusTooManyRequests {
		t.Fatalf("a request without the secret naming a new Cf-Connecting-Ip = %d; want 429 on the edge's budget", code)
	}
}
