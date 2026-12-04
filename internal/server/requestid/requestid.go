// Package requestid gives every HTTP request a short random ID: the
// reference a user can quote from an error page and the key that ties that
// report to the request's log lines and PostHog exceptions.
package requestid

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
)

// Header is the response header carrying the request's ID.
const Header = "X-Request-Id"

// LogKey is the structured-log attribute (and PostHog property) name.
const LogKey = "request_id"

type ctxKey struct{}

// encoding is lowercase RFC 4648 base32 without padding: no 0/1/8/9, so a
// user reading the ID aloud or retyping it cannot confuse 0 with o or 1 with l.
var encoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// New returns a fresh 10-character ID (48 random bits).
func New() string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return encoding.EncodeToString(b[:])
}

// With returns a copy of ctx carrying id.
func With(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// From returns the request ID on ctx, or "" outside a request.
func From(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// Middleware assigns the request its ID, sets it as the X-Request-Id response
// header, and stores it on the request context, both for From and as a log
// attribute every *Context log call for the request carries. An inbound
// X-Request-Id is ignored: the ID must be one this server minted, or a
// client could make its reports collide with someone else's log lines.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := New()
		w.Header().Set(Header, id)
		ctx := log.ContextWith(With(r.Context(), id), LogKey, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
