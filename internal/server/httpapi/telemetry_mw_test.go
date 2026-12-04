package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/server/telemetry"
)

// TestTelemetryMWPreservesFlusher asserts the wrapped writer still satisfies
// http.Flusher after the telemetry middleware wrap (SSE handlers type-assert
// it). It drives the ENABLED path so the statusRecorder wrap actually runs:
// sawFlusher proves the type-assertion survives the wrap, and rec.Flushed
// proves statusRecorder.Flush forwards to the underlying writer.
func TestTelemetryMWPreservesFlusher(t *testing.T) {
	t.Parallel()
	tel, err := telemetry.New(context.Background(), telemetry.Config{
		Enabled: true, Token: "phc_test", Endpoint: "127.0.0.1:1", SampleRate: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = tel.Shutdown(ctx)
	})
	s := &Server{}
	s.WithTelemetry(tel)

	rec := httptest.NewRecorder()
	var sawFlusher bool
	h := s.telemetryMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := w.(http.Flusher)
		sawFlusher = ok
		if ok {
			f.Flush() // must forward to the underlying recorder
		}
		w.WriteHeader(200)
	}))
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if !sawFlusher {
		t.Fatal("Flusher not preserved through enabled telemetry middleware")
	}
	if !rec.Flushed {
		t.Fatal("Flush not forwarded to underlying writer")
	}
}

// The middleware starts each request's memo of app lookups, telemetry or
// not, and gives an event stream none.
func TestTelemetryMWStartsTheRequestMemo(t *testing.T) {
	t.Parallel()
	s := &Server{}
	var active bool
	h := s.telemetryMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active = reqmemo.Active(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	if !active {
		t.Fatal("a request has no memo")
	}
	stream := httptest.NewRequest("GET", "/api/v1/repos/o/r/events?repo=1", nil)
	stream.Header.Set("Accept", "text/event-stream")
	h.ServeHTTP(httptest.NewRecorder(), stream)
	if active {
		t.Fatal("an event stream has a memo")
	}
}

func TestTelemetryMWNilIsPassthrough(t *testing.T) {
	t.Parallel()
	s := &Server{}
	called := false
	h := s.telemetryMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(204)
	}))
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, httptest.NewRequest("GET", "/x", nil))
	if !called || rw.Code != 204 {
		t.Fatalf("passthrough broke: called=%v code=%d", called, rw.Code)
	}
}

// TestTelemetryMWSeesRoutePattern confirms routing through a chi mux populates
// RoutePattern; the middleware must read the low-cardinality pattern, not the
// raw path. We assert indirectly: the handler observes the matched pattern via
// chi.RouteContext after the wrap.
func TestTelemetryMWSeesRoutePattern(t *testing.T) {
	t.Parallel()
	s := &Server{}
	r := chi.NewRouter()
	r.Use(s.telemetryMW)
	var gotPattern string
	r.Get("/repos/{ns}/{name}", func(w http.ResponseWriter, req *http.Request) {
		gotPattern = chi.RouteContext(req.Context()).RoutePattern()
		w.WriteHeader(200)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/repos/joel/gitstack", nil))
	if gotPattern != "/repos/{ns}/{name}" {
		t.Fatalf("route pattern = %q, want /repos/{ns}/{name}", gotPattern)
	}
}
