// Package cspnonce mints a per-request CSP nonce and carries it through the
// request context, so server-rendered pages can stamp it on their inline
// <script> blocks and the security-header middleware can authorize exactly
// those blocks in the Content-Security-Policy header.
package cspnonce

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"

	"github.com/a-h/templ"
)

type ctxKey struct{}

// Middleware generates a fresh 128-bit nonce for every request and stores it
// twice: under templ's nonce key (templ script components and nonce={ ... }
// attributes read it during render) and under this package's key (the
// security-header middleware reads it to build the CSP header).
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := New()
		ctx := templ.WithNonce(r.Context(), nonce)
		ctx = context.WithValue(ctx, ctxKey{}, nonce)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// New returns a fresh base64 nonce. Exposed for tests and non-HTTP renders.
func New() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read only fails when the OS entropy source is broken; an
		// unguessable nonce is impossible then, so fail closed with a value
		// that authorizes nothing rather than something predictable.
		return ""
	}
	return base64.RawStdEncoding.EncodeToString(b[:])
}

// FromContext returns the request's nonce, or "" outside Middleware.
func FromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxKey{}).(string)
	return v
}
