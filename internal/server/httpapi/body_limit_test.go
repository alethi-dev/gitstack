package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// limitBody caps every body under it, and a route's ownBodyLimit replaces
// that cap, larger or smaller, for that route alone.
func TestOwnBodyLimitReplacesTheBackstop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		own   int64 // 0: the backstop alone
		n     int
		fails bool
	}{
		{name: "under the backstop", n: 10},
		{name: "over the backstop", n: 11, fails: true},
		{name: "over the backstop, under the route's own", own: 100, n: 50},
		{name: "over the route's own", own: 100, n: 101, fails: true},
		{name: "a route's own under the backstop", own: 5, n: 6, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			var h http.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, err = io.ReadAll(r.Body) })
			if tc.own > 0 {
				h = ownBodyLimit(tc.own)(h)
			}
			h = limitBody(10)(h)
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("a", tc.n))))
			if (err != nil) != tc.fails {
				t.Errorf("read %d bytes: %v; want failure %v", tc.n, err, tc.fails)
			}
		})
	}
}
