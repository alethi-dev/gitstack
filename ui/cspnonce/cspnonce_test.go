package cspnonce

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a-h/templ"
)

func TestMiddlewareMintsPerRequestNonce(t *testing.T) {
	var fromPkg, fromTempl string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fromPkg = FromContext(r.Context())
		fromTempl = templ.GetNonce(r.Context())
	}))

	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if fromPkg == "" {
			t.Fatal("nonce missing from package context key")
		}
		if fromPkg != fromTempl {
			t.Fatalf("package nonce %q != templ nonce %q — CSP header would not authorize rendered scripts", fromPkg, fromTempl)
		}
		if seen[fromPkg] {
			t.Fatalf("nonce %q repeated across requests", fromPkg)
		}
		seen[fromPkg] = true
	}
}

func TestFromContextOutsideMiddleware(t *testing.T) {
	if got := FromContext(t.Context()); got != "" {
		t.Fatalf("FromContext without middleware = %q, want empty", got)
	}
}
