package githuboauth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestPendingStorePutTakeSingleUse(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })
	s.Put(context.Background(), "state-1", Pending{Next: "/joel/site", ExpiresAt: now.Add(10 * time.Minute)})

	got, ok, _ := s.Take(context.Background(), "state-1")
	if !ok {
		t.Fatal("Take(state-1): missing")
	}
	if got.Next != "/joel/site" {
		t.Errorf("Next = %q; want /joel/site", got.Next)
	}
	if _, ok, _ := s.Take(context.Background(), "state-1"); ok {
		t.Errorf("Take(state-1) twice: returned ok=true; want single-use")
	}
}

func TestPendingStoreExpiresAfterTTL(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })
	s.Put(context.Background(), "state-1", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})

	// Advance past the TTL.
	clock = now.Add(11 * time.Minute)
	if _, ok, _ := s.Take(context.Background(), "state-1"); ok {
		t.Errorf("Take past TTL: ok=true; want false")
	}
}

func TestPendingStoreSweepRemovesExpired(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })
	s.Put(context.Background(), "a", Pending{Next: "/", ExpiresAt: now.Add(1 * time.Minute)})
	s.Put(context.Background(), "b", Pending{Next: "/", ExpiresAt: now.Add(20 * time.Minute)})

	clock = now.Add(5 * time.Minute)
	s.Sweep(context.Background())

	if _, ok, _ := s.Take(context.Background(), "a"); ok {
		t.Errorf("a not swept")
	}
	if _, ok, _ := s.Take(context.Background(), "b"); !ok {
		t.Errorf("b swept incorrectly")
	}
}

// TestPendingStorePutRejectsWhenFullAndRecovers proves the public OAuth
// initiation surface is bounded (#135): at MaxPending entries Put returns
// ErrStoreFull, and capacity recovers via Take (normal completion) and
// Sweep (TTL expiry).
func TestPendingStorePutRejectsWhenFullAndRecovers(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })

	for i := 0; i < MaxPending; i++ {
		if err := s.Put(context.Background(), fmt.Sprintf("state-%d", i), Pending{Next: "/", ClientKey: fmt.Sprintf("c-%d", i/MaxPendingPerClient), ExpiresAt: now.Add(10 * time.Minute)}); err != nil {
			t.Fatalf("Put #%d: %v", i, err)
		}
	}
	if got, _ := s.Len(context.Background()); got != MaxPending {
		t.Fatalf("Len = %d; want %d", got, MaxPending)
	}
	if err := s.Put(context.Background(), "one-too-many", Pending{Next: "/", ClientKey: "a-new-client", ExpiresAt: now.Add(10 * time.Minute)}); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("Put over cap err = %v; want ErrStoreFull", err)
	}
	// Overwriting an existing key is not growth and stays allowed at cap.
	if err := s.Put(context.Background(), "state-0", Pending{Next: "/updated", ClientKey: "c-0", ExpiresAt: now.Add(10 * time.Minute)}); err != nil {
		t.Fatalf("Put overwrite at cap: %v", err)
	}

	// Take frees a slot (normal completion path).
	if _, ok, _ := s.Take(context.Background(), "state-1"); !ok {
		t.Fatal("Take(state-1): missing")
	}
	if err := s.Put(context.Background(), "fresh-after-take", Pending{Next: "/", ClientKey: "a-new-client", ExpiresAt: now.Add(10 * time.Minute)}); err != nil {
		t.Fatalf("Put after Take: %v", err)
	}

	// TTL expiry recovers WITHOUT a janitor tick: Put reclaims expired
	// entries inline when it finds the store at its cap.
	clock = now.Add(11 * time.Minute)
	if err := s.Put(context.Background(), "fresh-after-expiry", Pending{Next: "/", ExpiresAt: clock.Add(10 * time.Minute)}); err != nil {
		t.Fatalf("Put after expiry (no explicit Sweep): %v", err)
	}
	if got, _ := s.Len(context.Background()); got != 1 {
		t.Fatalf("post-recovery Len = %d; want 1 (expired entries reclaimed)", got)
	}
}

// One client cannot fill the store: past MaxPendingPerClient its own
// oldest sign-in gives way, and another client is untouched.
func TestPendingStorePerClientCap(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	if err := s.Put(context.Background(), "other", Pending{Next: "/", ClientKey: "198.51.100.2", ExpiresAt: now.Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		if err := s.Put(context.Background(), fmt.Sprintf("flood-%d", i), Pending{Next: "/", ClientKey: "203.0.113.9", ExpiresAt: now.Add(10 * time.Minute)}); err != nil {
			t.Fatalf("flood Put #%d: %v", i, err)
		}
	}
	if got, _ := s.Len(context.Background()); got != MaxPendingPerClient+1 {
		t.Fatalf("Len = %d; want %d (one client's cap, plus the other client)", got, MaxPendingPerClient+1)
	}
	if _, ok, _ := s.Take(context.Background(), "other"); !ok {
		t.Error("the flood cancelled another client's sign-in")
	}
	if _, ok, _ := s.Take(context.Background(), "flood-0"); ok {
		t.Error("the flooding client's oldest sign-in survived its cap")
	}
	if _, ok, _ := s.Take(context.Background(), "flood-999"); !ok {
		t.Error("the flooding client's newest sign-in was dropped")
	}
	if got, want := s.Evicted(), uint64(1000-MaxPendingPerClient); got != want {
		t.Errorf("Evicted = %d; want %d (every flood state past the cap)", got, want)
	}
}
