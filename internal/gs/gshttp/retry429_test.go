package gshttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubSleep replaces sleepFn with an instant recorder for the test's
// duration and returns the recorded waits.
func stubSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var mu sync.Mutex
	waits := []time.Duration{}
	orig := sleepFn
	sleepFn = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { sleepFn = orig })
	return &waits
}

// A 429 with Retry-After is retried exactly once after the advertised wait;
// the retry's success is what the caller sees.
func Test429RetriedOnceHonoringRetryAfter(t *testing.T) {
	waits := stubSleep(t)
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			w.Header().Set("Retry-After", "3")
			http.Error(w, `{"error":{"code":"rate_limited"}}`, http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res, err := Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200 from the retry", res.StatusCode)
	}
	if calls != 2 {
		t.Fatalf("server saw %d requests; want 2 (one retry)", calls)
	}
	if len(*waits) != 1 || (*waits)[0] != 3*time.Second {
		t.Fatalf("waits = %v; want one 3s wait", *waits)
	}
}

// A second 429 is NOT retried again: it surfaces to the caller as a normal
// response carrying the server's message. No retry loops.
func Test429SecondRefusalSurfaces(t *testing.T) {
	waits := stubSleep(t)
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Retry-After", "1")
		http.Error(w, "slow down, alice", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	res, err := Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d; want the second 429 surfaced", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "slow down, alice") {
		t.Errorf("body = %q; want the server's message preserved", body)
	}
	if calls != 2 {
		t.Fatalf("server saw %d requests; want exactly 2 (one retry, never a loop)", calls)
	}
	if len(*waits) != 1 {
		t.Fatalf("waits = %v; want exactly one wait", *waits)
	}
}

// A 429 WITHOUT Retry-After is not retried at all.
func Test429WithoutRetryAfterNotRetried(t *testing.T) {
	waits := stubSleep(t)
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	res, err := Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d; want 429", res.StatusCode)
	}
	if calls != 1 {
		t.Fatalf("server saw %d requests; want 1 (no blind retry)", calls)
	}
	if len(*waits) != 0 {
		t.Fatalf("waits = %v; want none", *waits)
	}
}

// The advertised wait is capped so a hostile or misconfigured server cannot
// hang a CLI command for minutes.
func TestRetryAfterWaitIsCapped(t *testing.T) {
	waits := stubSleep(t)
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res, err := Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(*waits) != 1 || (*waits)[0] != retryAfterCap {
		t.Fatalf("waits = %v; want one wait capped at %v", *waits, retryAfterCap)
	}
}

// The retry replays the request BODY: a rate-limited POST is retried with
// the same payload, via req.GetBody.
func Test429RetryReplaysRequestBody(t *testing.T) {
	stubSleep(t)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		first := len(bodies) == 1
		mu.Unlock()
		if first {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	res, err := Client().Post(srv.URL, "application/json", strings.NewReader(`{"k":"v"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200 from the retry", res.StatusCode)
	}
	if len(bodies) != 2 || bodies[0] != `{"k":"v"}` || bodies[1] != `{"k":"v"}` {
		t.Fatalf("bodies = %q; want the same payload sent twice", bodies)
	}
}

func TestRetryAfterDelayParsing(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"", 0, false},
		{"nonsense", 0, false},
		{"Tue, 04 Aug 2026 09:00:00 GMT", 0, false}, // HTTP-date: skip, don't guess
		{"-1", 0, false},
		{"0", time.Second, true}, // clamped up to the 1s floor
		{"1", time.Second, true},
		{"7", 7 * time.Second, true},
		{"3600", retryAfterCap, true},
	} {
		got, ok := retryAfterDelay(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("retryAfterDelay(%q) = (%v, %v); want (%v, %v)", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}
