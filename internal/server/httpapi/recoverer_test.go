package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
)

func contextWithAuthVia(ctx context.Context, via string) context.Context {
	return context.WithValue(ctx, ctxKeyAuthVia, via)
}

func TestRecovererTurnsPanicInto500(t *testing.T) {
	t.Parallel()
	s := &Server{}
	h := s.recoverer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("kaboom")
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/x", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rr.Code)
	}
}

func TestRecovererRepanicsAbortHandler(t *testing.T) {
	t.Parallel()
	s := &Server{}
	h := s.recoverer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Error("ErrAbortHandler was swallowed")
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
}

func TestCSRFExemptsIngest(t *testing.T) {
	t.Parallel()
	s := &Server{}
	called := false
	h := s.csrf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	req := httptest.NewRequest("POST", "/_ingest/e/", nil)
	req = req.WithContext(contextWithAuthVia(req.Context(), "cookie"))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !called {
		t.Error("POST /_ingest/e/ blocked by csrf middleware")
	}
}

// A panic in a handler answers each kind of client in its own shape, always
// naming the request, and logs the stack under the same request ID.
func TestRecovererRendersUIErrorForBrowsers(t *testing.T) {
	var buf bytes.Buffer
	log.Init(log.WithWriter(&buf))
	t.Cleanup(func() { log.Init() })

	h := newTestServerWithUIRoutes(t, nil, nil)
	h.(chi.Router).Get("/test-panic", func(http.ResponseWriter, *http.Request) {
		panic("kaboom")
	})

	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    func(body, ref string) bool
	}{
		// The light-theme cookie still applies: the recoverer sits outside
		// the theme middleware.
		{"browser", map[string]string{"Accept": "text/html", "Cookie": "gs_theme=light"}, func(body, ref string) bool {
			return strings.Contains(body, "Something went wrong on our side") && strings.Contains(body, ">"+ref+"<") &&
				strings.Contains(body, `data-theme="light"`)
		}},
		{"htmx", map[string]string{"HX-Request": "true", "Accept": "text/html"}, func(body, ref string) bool {
			return strings.TrimSpace(body) == "Something went wrong on our side (ref "+ref+")."
		}},
		{"api", map[string]string{"Accept": "application/json"}, func(body, ref string) bool {
			return strings.Contains(body, `"code":"internal"`) && strings.Contains(body, `"request_id":"`+ref+`"`)
		}},
	} {
		buf.Reset()
		req := httptest.NewRequest(http.MethodGet, "/test-panic", nil)
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		ref := w.Header().Get(requestid.Header)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", tc.name, w.Code)
		}
		if !tc.want(w.Body.String(), ref) {
			t.Errorf("%s: unexpected body for ref %q: %s", tc.name, ref, w.Body.String())
		}
		logs := buf.String()
		if !strings.Contains(logs, `"msg":"panic recovered"`) || !strings.Contains(logs, `"request_id":"`+ref+`"`) || !strings.Contains(logs, `"stack":"goroutine`) {
			t.Errorf("%s: panic log missing message, request_id, or stack: %s", tc.name, logs)
		}
	}
}
