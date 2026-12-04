package server

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// One signed-out visitor gets a burst of searches, then one a second;
// another IP keeps its own budget.
func TestAnonSearchGate_RateLimitsPerIP(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	g := &anonSearchGate{now: func() time.Time { return now }}
	for i := range anonSearchBurst {
		if !g.allow("1.2.3.4") {
			t.Fatalf("search %d refused inside the burst", i)
		}
	}
	if g.allow("1.2.3.4") {
		t.Fatal("search past the burst allowed")
	}
	if !g.allow("5.6.7.8") {
		t.Fatal("another IP shares the first one's budget")
	}
	now = now.Add(time.Second)
	if !g.allow("1.2.3.4") {
		t.Fatal("no token back after a second")
	}
}

// Signed-out searches share anonSearchSlots of the engine at once, so a
// flood of them never holds more: a second one waits, then gets a 503.
func TestAnonSearchLimited_OneSlotForSignedOut(t *testing.T) {
	t.Parallel()
	// No session cookie: currentUser reports a signed-out caller without
	// touching the stores.
	s := &Server{}
	release := make(chan struct{})
	var running atomic.Int32
	gate := s.anonSearchLimited(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		<-release
	})
	done := make(chan struct{})
	go func() {
		gate(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/-/nav/search", nil))
		close(done)
	}()
	for running.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	w := httptest.NewRecorder()
	gate(w, httptest.NewRequest(http.MethodGet, "/-/nav/search", nil))
	if w.Code != http.StatusServiceUnavailable || time.Since(start) < anonSearchWait {
		t.Fatalf("second signed-out search = %d after %v; want 503 after waiting %v", w.Code, time.Since(start), anonSearchWait)
	}
	close(release)
	<-done
	if rel, ok := s.anonSearch.acquire(httptest.NewRequest(http.MethodGet, "/", nil)); !ok {
		t.Fatal("slot not released")
	} else {
		rel()
	}
}

// An IPv6 visitor is handed a whole /64, so every address in it shares one
// budget: rotating the low bits does not buy a fresh burst.
func TestAnonSearchLimited_IPv6SharesSlash64(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	s := &Server{}
	s.anonSearch.now = func() time.Time { return now }
	gate := s.anonSearchLimited(func(http.ResponseWriter, *http.Request) {})
	search := func(remote string) int {
		r := httptest.NewRequest(http.MethodGet, "/-/nav/search", nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		gate(w, r)
		return w.Code
	}
	for i := range anonSearchBurst {
		if code := search("[2001:db8::1]:1234"); code != http.StatusOK {
			t.Fatalf("search %d = %d inside the burst; want 200", i, code)
		}
	}
	if code := search("[2001:db8::2]:1234"); code != http.StatusTooManyRequests {
		t.Fatalf("another address in the same /64 = %d; want 429", code)
	}
	if code := search("[2001:db8:0:1::1]:1234"); code != http.StatusOK {
		t.Fatalf("an address in another /64 = %d; want 200", code)
	}
	if code := search("192.0.2.1:1234"); code != http.StatusOK {
		t.Fatalf("an IPv4 address = %d; want 200", code)
	}
}
