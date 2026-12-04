package signup

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestThrottleBurstThenHourlyRefill(t *testing.T) {
	clk := time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)
	th := NewThrottle(func() time.Time { return clk }, 2)

	for i := 0; i < 2; i++ {
		if !th.AllowSignup() {
			t.Fatalf("signup %d within cap denied", i)
		}
	}
	if th.AllowSignup() {
		t.Fatal("signup over cap admitted")
	}
	if got := th.Rejected(); got != 1 {
		t.Fatalf("Rejected = %d; want 1", got)
	}

	// Cap 2/hour refills one admission every 30 minutes.
	clk = clk.Add(30 * time.Minute)
	if !th.AllowSignup() {
		t.Fatal("signup after refill denied")
	}
	if th.AllowSignup() {
		t.Fatal("second signup after single refill admitted")
	}
}

func TestThrottleDisabled(t *testing.T) {
	// hourlyCap <= 0 disables the cap: nil throttle, everything admitted,
	// nothing counted. This is also the nil-receiver contract the health
	// collector and the callback wiring rely on.
	th := NewThrottle(time.Now, 0)
	if th != nil {
		t.Fatalf("NewThrottle(0) = %v; want nil", th)
	}
	for i := 0; i < 100; i++ {
		if !th.AllowSignup() {
			t.Fatal("disabled throttle denied a signup")
		}
	}
	if th.Rejected() != 0 {
		t.Errorf("disabled throttle Rejected = %d; want 0", th.Rejected())
	}
}

func TestCapReached(t *testing.T) {
	count := func(n int64, err error) func(context.Context) (int64, error) {
		return func(context.Context) (int64, error) { return n, err }
	}
	for _, tc := range []struct {
		name string
		c    Cap
		want bool
	}{
		{"no cap", Cap{Limit: 0, Count: count(99, nil)}, false},
		{"no count wired", Cap{Limit: 5}, false},
		{"one under", Cap{Limit: 5, Count: count(4, nil)}, false},
		{"at the cap", Cap{Limit: 5, Count: count(5, nil)}, true},
		{"over the cap", Cap{Limit: 5, Count: count(6, nil)}, true},
		{"count fails open", Cap{Limit: 5, Count: count(9, errors.New("db down"))}, false},
	} {
		if got := tc.c.Reached(context.Background()); got != tc.want {
			t.Errorf("%s: Reached = %v; want %v", tc.name, got, tc.want)
		}
	}
}
