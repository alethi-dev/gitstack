package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestHandleEventsReturnsOnServerShutdown(t *testing.T) {
	t.Parallel()
	testStreamEndsOn(t, (*Server).BeginShutdown)
}

// Shutdown's first step, the git drain, ends the event streams at once:
// the browser reconnects to the new server, not after the drain.
func TestHandleEventsReturnsWhenTheGitDrainBegins(t *testing.T) {
	t.Parallel()
	testStreamEndsOn(t, (*Server).BeginDrain)
}

func testStreamEndsOn(t *testing.T, stop func(*Server)) {
	srv := &Server{
		bus:      events.New(),
		shutdown: make(chan struct{}),
	}
	req := httptest.NewRequest("GET", "/api/v1/repos/joel/demo/events?review=R1", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyRepo, &registry.Repo{
		ID:        repotest.ID("joel", "demo"),
		Namespace: "joel",
		Name:      "demo",
	}))
	w := newFlushRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.handleEvents(w, req)
	}()

	select {
	case <-w.flushed:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not flush initial event")
	}

	stop(srv)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not return after server shutdown")
	}
}

// A stream asked for once shutdown began is refused with a 503, which
// sends the browser to its backoff and then to the new server.
func TestHandleEventsRefusesANewStreamWhileShuttingDown(t *testing.T) {
	t.Parallel()
	srv := &Server{bus: events.New(), shutdown: make(chan struct{})}
	srv.BeginDrain()
	req := httptest.NewRequest("GET", "/api/v1/repos/joel/demo/events?review=R1", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyRepo, &registry.Repo{
		ID: repotest.ID("joel", "demo"), Namespace: "joel", Name: "demo",
	}))
	w := httptest.NewRecorder()
	srv.handleEvents(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d; want 503", w.Code)
	}
}

type flushRecorder struct {
	header  http.Header
	flushed chan struct{}
	once    sync.Once
}

func newFlushRecorder() *flushRecorder {
	return &flushRecorder{
		header:  make(http.Header),
		flushed: make(chan struct{}),
	}
}

func (w *flushRecorder) Header() http.Header {
	return w.header
}

func (w *flushRecorder) WriteHeader(int) {}

func (w *flushRecorder) Write(p []byte) (int, error) {
	return len(p), nil
}

func (w *flushRecorder) Flush() {
	w.once.Do(func() {
		close(w.flushed)
	})
}
