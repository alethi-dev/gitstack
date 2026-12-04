package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// TestHealthReportsWhetherTheRequestCameThroughATrustedProxy: the public
// health check says whether the request that asked came through a proxy
// the server trusts (a listed peer, or the Cloudflare origin secret
// matched), so the deploy tooling can ask production through Cloudflare
// before deploying. It is a yes or no about the asking request only: no
// secret, digest, proxy list or address is in the answer.
func TestHealthReportsWhetherTheRequestCameThroughATrustedProxy(t *testing.T) {
	const secret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	origin, err := clientip.ParseOriginSecret([]string{secret})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clientip.Use(clientip.Proxies{}.WithOriginSecret(origin)))
	srv := newTestServerWithSeed(t)
	health := func(header string) (bool, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.RemoteAddr = "100.64.0.3:1000"
		req.Header.Set("X-Forwarded-For", "172.70.94.180")
		if header != "" {
			req.Header.Set(clientip.OriginHeader, header)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		var out struct {
			ViaTrustedProxy *bool `json:"via_trusted_proxy"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ViaTrustedProxy == nil {
			t.Fatalf("health = %d %s; want via_trusted_proxy", w.Code, w.Body)
		}
		return *out.ViaTrustedProxy, w.Body.String()
	}
	if got, body := health(secret); !got || strings.Contains(body, secret) {
		t.Errorf("with the secret: via_trusted_proxy = %v, body %s", got, body)
	}
	if got, _ := health("not-the-secret-not-the-secret-not-the-secret"); got {
		t.Error("with a wrong secret: via_trusted_proxy = true")
	}
	if got, _ := health(""); got {
		t.Error("with no secret: via_trusted_proxy = true")
	}
}
