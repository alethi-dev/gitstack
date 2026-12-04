package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/requestid"
)

// Every response, API and page alike, carries a server-minted request ID.
func TestRequestIDOnAPIAndPageResponses(t *testing.T) {
	t.Parallel()
	h := newTestServerWithUIRoutes(t, nil, nil)
	shape := regexp.MustCompile(`^[a-z2-7]{10}$`)
	for _, path := range []string{"/health", "/api/v1/me", "/login", "/no/such/page"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(requestid.Header, "client-chosen")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if got := w.Header().Get(requestid.Header); !shape.MatchString(got) {
			t.Errorf("%s: X-Request-Id = %q, want a server-minted ID", path, got)
		}
	}
}

// A 5xx envelope names the request; a 4xx one stays as it was.
func TestErrorEnvelopeRequestIDOn5xxOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		want   bool
	}{{http.StatusInternalServerError, true}, {http.StatusNotFound, false}} {
		h := requestid.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, tc.status, "x", "x")
		}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
		var env struct {
			Error struct {
				RequestID string `json:"request_id"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("%d: body not JSON: %v", tc.status, err)
		}
		got := env.Error.RequestID
		if tc.want && got != w.Header().Get(requestid.Header) {
			t.Errorf("%d: request_id = %q, want header %q", tc.status, got, w.Header().Get(requestid.Header))
		}
		if !tc.want && got != "" {
			t.Errorf("%d: request_id = %q, want none", tc.status, got)
		}
	}
}
