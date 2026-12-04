package githubapp

import (
	"net/http"
	"testing"
	"time"
)

func rlResp(status int, h map[string]string) *http.Response {
	r := &http.Response{StatusCode: status, Header: http.Header{}}
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return r
}

func TestIsRateLimited(t *testing.T) {
	// 429 is always a rate limit.
	if !isRateLimited(rlResp(429, nil)) {
		t.Fatal("429 should be rate limited")
	}
	// 403 with remaining=0 is a primary-limit exhaustion.
	if !isRateLimited(rlResp(403, map[string]string{"X-RateLimit-Remaining": "0"})) {
		t.Fatal("403 + remaining 0 should be rate limited")
	}
	// 403 with Retry-After is a secondary limit.
	if !isRateLimited(rlResp(403, map[string]string{"Retry-After": "30"})) {
		t.Fatal("403 + Retry-After should be rate limited")
	}
	// A plain 403 (e.g. post-as-self permission block) must pass through.
	if isRateLimited(rlResp(403, nil)) {
		t.Fatal("plain 403 must pass through, not be treated as rate limit")
	}
	// A 403 with remaining>0 is not a rate limit either.
	if isRateLimited(rlResp(403, map[string]string{"X-RateLimit-Remaining": "12"})) {
		t.Fatal("403 with remaining>0 must pass through")
	}
}

func TestRateLimitWait(t *testing.T) {
	now := time.Unix(1000, 0)
	if got := rateLimitWait(rlResp(429, map[string]string{"Retry-After": "5"}), now); got != 5*time.Second {
		t.Fatalf("Retry-After: want 5s, got %s", got)
	}
	reset := rlResp(403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1030"})
	if got := rateLimitWait(reset, now); got != 30*time.Second {
		t.Fatalf("reset header: want 30s, got %s", got)
	}
	// No usable signal -> zero wait.
	if got := rateLimitWait(rlResp(403, nil), now); got != 0 {
		t.Fatalf("no signal: want 0, got %s", got)
	}
	// Reset in the past -> zero wait (don't sleep negatively).
	past := rlResp(403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "900"})
	if got := rateLimitWait(past, now); got != 0 {
		t.Fatalf("past reset: want 0, got %s", got)
	}
}
