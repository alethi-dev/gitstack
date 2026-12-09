package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestBoundedMutationTimeoutReturns503 is the core acceptance shape: a
// mutation that stalls past the deadline fails loudly, promptly, and
// retryably instead of hanging.
func TestBoundedMutationTimeoutReturns503(t *testing.T) {
	t.Parallel()
	s := &Server{mutationTimeout: 30 * time.Millisecond}
	h := s.boundedMutation(func(w http.ResponseWriter, r *http.Request) {
		// Simulate the stalled op append: block until the server-side
		// deadline kills the work, then surface the dead context the way
		// the real handlers do.
		<-r.Context().Done()
		writeInternalErr(r.Context(), w, "append_bundle", r.Context().Err())
	})

	rec := httptest.NewRecorder()
	start := time.Now()
	h(rec, httptest.NewRequest("POST", "/threads/x/reply", nil))
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("wrapper took %v; want prompt failure at the deadline", elapsed)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("503 without Retry-After header")
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"server_overloaded"`) {
		t.Errorf("body missing code=server_overloaded; got: %s", body)
	}
	if !strings.Contains(body, `"saved":false`) {
		t.Errorf("body missing saved:false; got: %s", body)
	}
}

// TestBoundedMutationTimeoutAfterDurableAppendSaysSaved: when the deadline
// fires after the op-log append committed (the aggregate tail stalled), the
// envelope must say the change was saved so the client does not blindly
// retry and duplicate the op.
func TestBoundedMutationTimeoutAfterDurableAppendSaysSaved(t *testing.T) {
	t.Parallel()
	s := &Server{mutationTimeout: 30 * time.Millisecond}
	h := s.boundedMutation(func(w http.ResponseWriter, r *http.Request) {
		mutationDurable(r.Context())
		<-r.Context().Done()
		// The aggregate tail maps context errors to 499 client_closed;
		// the wrapper must still report the overload, not client_closed.
		writeClientClosed(w)
	})

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("POST", "/threads/x/reply", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503; body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"saved":true`) {
		t.Errorf("body missing saved:true; got: %s", body)
	}
	if !strings.Contains(body, "saved") || !strings.Contains(body, `"server_overloaded"`) {
		t.Errorf("unexpected envelope: %s", body)
	}
}

// TestBoundedMutationPassesThroughFastResponses: the buffered wrapper must
// be invisible on the healthy path, preserving status, headers, and body.
func TestBoundedMutationPassesThroughFastResponses(t *testing.T) {
	t.Parallel()
	s := &Server{} // zero timeout field means the production default
	h := s.boundedMutation(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		writeJSON(w, http.StatusCreated, map[string]string{"ok": "yes"})
	})

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("POST", "/threads/x/reply", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != `"abc"` {
		t.Errorf("ETag = %q; want %q", got, `"abc"`)
	}
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Errorf("unexpected Retry-After %q on success", got)
	}
	if !strings.Contains(rec.Body.String(), `"ok":"yes"`) {
		t.Errorf("body = %s; want the handler's JSON", rec.Body.String())
	}
}

// TestBoundedMutationPropagatesPanics: a panic inside the wrapped handler
// must re-raise on the request goroutine so the recoverer middleware still
// turns it into a 500 instead of killing the process.
func TestBoundedMutationPropagatesPanics(t *testing.T) {
	t.Parallel()
	s := &Server{mutationTimeout: time.Second}
	h := s.boundedMutation(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})
	got := func() (p any) {
		defer func() { p = recover() }()
		h(httptest.NewRecorder(), httptest.NewRequest("POST", "/x", nil))
		return nil
	}()
	if got != "boom" {
		t.Fatalf("recovered %v; want the handler's panic value", got)
	}
}

// TestBoundedMutationClientCancelDoesNotFake503: a client disconnect is not
// a server overload; the wrapper must not emit the overload envelope.
func TestBoundedMutationClientCancelDoesNotFake503(t *testing.T) {
	t.Parallel()
	s := &Server{mutationTimeout: 5 * time.Second}
	started := make(chan struct{})
	h := s.boundedMutation(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	rec := httptest.NewRecorder()
	start := time.Now()
	h(rec, httptest.NewRequest("POST", "/x", nil).WithContext(ctx))
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("wrapper took %v after client cancel; want prompt return", elapsed)
	}
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("client cancel produced 503: %s", rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Error("client cancel set Retry-After")
	}
}

// TestReviewsSubmitDeadlineSurfacesAs503 exercises the real submit route
// through the router: with the deadline already expired, the mutation fails
// with the overload envelope, not a misleading internal_error.
func TestReviewsSubmitDeadlineSurfacesAs503(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	srv.mutationTimeout = time.Nanosecond

	res := doAuthPOST(t, ts, "/api/v1/repos/tester/demo/reviews/R1/submit",
		`{"ops":[{"op":"comment_created","body":"hi"}]}`, "test-token")
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503; body=%s", res.StatusCode, body)
	}
	if res.Header.Get("Retry-After") == "" {
		t.Error("503 without Retry-After header")
	}
	if !strings.Contains(string(body), `"server_overloaded"`) {
		t.Errorf("body missing code=server_overloaded; got: %s", body)
	}
}
