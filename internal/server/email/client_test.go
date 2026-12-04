package email

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

func testMessage() Message {
	return Message{
		To:      "ada@example.com",
		Subject: "hello",
		HTML:    "<p>hi</p>",
		Text:    "hi",
	}
}

// captureLogs routes the global logger into a buffer for the duration of
// the test and restores it after.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.L()
	log.Set(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { log.Set(prev) })
	return &buf
}

func TestSendSuccess(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e_123"}`))
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL))
	if err := c.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Bearer re_test_key" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotBody["from"] != "GitStack <notifications@gitstack.sh>" {
		t.Errorf("from = %v", gotBody["from"])
	}
	to, _ := gotBody["to"].([]any)
	if len(to) != 1 || to[0] != "ada@example.com" {
		t.Errorf("to = %v", gotBody["to"])
	}
	if gotBody["subject"] != "hello" || gotBody["html"] != "<p>hi</p>" || gotBody["text"] != "hi" {
		t.Errorf("payload = %v", gotBody)
	}
}

func TestSendPermanentErrorDoesNotRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"statusCode":422,"name":"validation_error","message":"invalid from address"}`))
	}))
	defer srv.Close()

	c := New("re_test_key", "bogus", WithEndpoint(srv.URL), WithBackoffBase(time.Millisecond))
	err := c.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send: want error")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("calls = %d, want 1 (4xx must not retry)", n)
	}
	if !strings.Contains(err.Error(), "422") || !strings.Contains(err.Error(), "invalid from address") {
		t.Errorf("error %q missing status/detail", err)
	}
	if strings.Contains(err.Error(), "re_test_key") {
		t.Errorf("error %q leaks the API key", err)
	}
}

func TestSendRetriesTransientThenSucceeds(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e_123"}`))
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>",
		WithEndpoint(srv.URL), WithBackoffBase(time.Millisecond))
	if err := c.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("calls = %d, want 3", n)
	}
}

func TestSendRetriesRateLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e_123"}`))
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>",
		WithEndpoint(srv.URL), WithBackoffBase(time.Millisecond))
	if err := c.Send(context.Background(), testMessage()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("calls = %d, want 2", n)
	}
}

func TestSendRetryBudgetExhausted(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>",
		WithEndpoint(srv.URL), WithBackoffBase(time.Millisecond), WithMaxAttempts(3))
	err := c.Send(context.Background(), testMessage())
	if err == nil {
		t.Fatal("Send: want error")
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("calls = %d, want 3", n)
	}
	if !strings.Contains(err.Error(), "after 3 attempts") || !strings.Contains(err.Error(), "503") {
		t.Errorf("error %q missing attempts/status", err)
	}
}

func TestSendCanceledDuringBackoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := New("re_test_key", "GitStack <notifications@gitstack.sh>",
		WithEndpoint(srv.URL), WithBackoffBase(time.Hour))
	start := time.Now()
	err := c.Send(ctx, testMessage())
	if err == nil {
		t.Fatal("Send: want error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("Send blocked %v with canceled context", elapsed)
	}
}

func TestSendLogOnlyModeWhenKeyUnset(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("log-only mode must not call Resend")
	}))
	defer srv.Close()
	buf := captureLogs(t)

	c := New("", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL))
	if c.Enabled() {
		t.Error("Enabled() = true with no key")
	}
	msg := testMessage()
	msg.Text = "accept here: https://example.com/invite/tok123"
	if err := c.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	logged := buf.String()
	for _, want := range []string{"ada@example.com", "hello", "https://example.com/invite/tok123"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log output missing %q:\n%s", want, logged)
		}
	}
}

func TestSendValidatesMessage(t *testing.T) {
	c := New("re_test_key", "GitStack <notifications@gitstack.sh>")
	if err := c.Send(context.Background(), Message{Subject: "s"}); err == nil {
		t.Error("want error for missing recipient")
	}
	if err := c.Send(context.Background(), Message{To: "a@b.c"}); err == nil {
		t.Error("want error for missing subject")
	}
}

func TestBackoffDelayDoubles(t *testing.T) {
	c := New("k", "f", WithBackoffBase(100*time.Millisecond))
	for i, want := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond} {
		if got := c.backoffDelay(i + 1); got != want {
			t.Errorf("backoffDelay(%d) = %v, want %v", i+1, got, want)
		}
	}
}

func TestSendIdempotencyKeyHeader(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Idempotency-Key"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notices@gitstack.sh>", WithEndpoint(srv.URL))
	msg := testMessage()
	if err := c.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	msg.IdempotencyKey = "outbox:42"
	if err := c.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "" || got[1] != "outbox:42" {
		t.Errorf("Idempotency-Key headers = %q; want none, then outbox:42", got)
	}
	msg.IdempotencyKey = strings.Repeat("k", 257)
	if err := c.Send(context.Background(), msg); err == nil {
		t.Error("want error for a key over 256 characters")
	}
}

func TestIsPermanent(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&apiError{Status: 422}, true},
		{&apiError{Status: 401}, true},
		{&apiError{Status: 429}, false},
		{&apiError{Status: 503}, false},
		{context.DeadlineExceeded, false},
	} {
		if got := IsPermanent(tc.err); got != tc.want {
			t.Errorf("IsPermanent(%v) = %v; want %v", tc.err, got, tc.want)
		}
	}
}

// A configured Reply-To goes out as Resend's reply_to on every message;
// none sends no reply_to at all.
func TestSendReplyTo(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	with := New("re_test_key", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL), WithReplyTo(" support@example.com "))
	without := New("re_test_key", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL))
	for _, c := range []*Client{with, without} {
		if err := c.Send(context.Background(), testMessage()); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if bodies[0]["reply_to"] != "support@example.com" {
		t.Errorf("reply_to = %v; want support@example.com", bodies[0]["reply_to"])
	}
	if _, ok := bodies[1]["reply_to"]; ok {
		t.Errorf("reply_to sent with none set: %v", bodies[1]["reply_to"])
	}
}
