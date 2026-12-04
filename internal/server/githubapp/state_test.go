package githubapp

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestPendingStorePutTakeSingleUse(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })
	s.Put(context.Background(), "state-1", PendingInstall{UserULID: "u1", Next: "/joel/site", ExpiresAt: now.Add(10 * time.Minute)})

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
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })
	s.Put(context.Background(), "state-1", PendingInstall{UserULID: "u1", ExpiresAt: now.Add(10 * time.Minute)})

	// Advance past the TTL.
	clock = now.Add(11 * time.Minute)
	if _, ok, _ := s.Take(context.Background(), "state-1"); ok {
		t.Errorf("Take past TTL: ok=true; want false")
	}
	if got, _ := s.Len(context.Background()); got != 0 {
		t.Errorf("Len after expired Take = %d; want 0", got)
	}
}

func TestPendingStoreSweepRemovesAbandoned(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	clock := now
	s := NewPendingStore(func() time.Time { return clock })
	// "a" is abandoned: the browser never comes back, so no Take runs.
	s.Put(context.Background(), "a", PendingInstall{UserULID: "u1", ExpiresAt: now.Add(1 * time.Minute)})
	s.Put(context.Background(), "b", PendingInstall{UserULID: "u1", ExpiresAt: now.Add(20 * time.Minute)})

	clock = now.Add(5 * time.Minute)
	s.Sweep(context.Background())

	if got, _ := s.Len(context.Background()); got != 1 {
		t.Errorf("Len after sweep = %d; want 1", got)
	}
	if _, ok, _ := s.Take(context.Background(), "a"); ok {
		t.Errorf("a not swept")
	}
	if _, ok, _ := s.Take(context.Background(), "b"); !ok {
		t.Errorf("b swept incorrectly")
	}
}

func TestPendingStoreRepeatedStartsEvictOldestPerUser(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	exp := now.Add(10 * time.Minute)

	s.Put(context.Background(), "other", PendingInstall{UserULID: "u2", ExpiresAt: exp})
	// u1 keeps restarting the flow well past the per-user cap.
	total := MaxPendingPerUser + 3
	for i := 0; i < total; i++ {
		s.Put(context.Background(), fmt.Sprintf("u1-%d", i), PendingInstall{UserULID: "u1", ExpiresAt: exp})
	}

	if got, _ := s.Len(context.Background()); got != MaxPendingPerUser+1 {
		t.Fatalf("Len = %d; want %d (per-user cap + other user)", got, MaxPendingPerUser+1)
	}
	// The oldest u1 entries were evicted, the newest MaxPendingPerUser kept.
	for i := 0; i < total; i++ {
		_, ok, _ := s.Take(context.Background(), fmt.Sprintf("u1-%d", i))
		want := i >= total-MaxPendingPerUser
		if ok != want {
			t.Errorf("Take(u1-%d) = %v; want %v", i, ok, want)
		}
	}
	// Another user's entry is untouched by u1's churn.
	if _, ok, _ := s.Take(context.Background(), "other"); !ok {
		t.Errorf("u2's entry evicted by u1's repeated starts")
	}
}

func TestPendingStoreGlobalCapEvictsOldest(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	exp := now.Add(10 * time.Minute)

	// Fill to the global cap with distinct users so the per-user cap
	// never triggers.
	for i := 0; i < MaxPending; i++ {
		s.Put(context.Background(), fmt.Sprintf("s-%d", i), PendingInstall{UserULID: fmt.Sprintf("u-%d", i), ExpiresAt: exp})
	}
	if got, _ := s.Len(context.Background()); got != MaxPending {
		t.Fatalf("Len = %d; want %d", got, MaxPending)
	}

	s.Put(context.Background(), "overflow", PendingInstall{UserULID: "u-new", ExpiresAt: exp})

	if got, _ := s.Len(context.Background()); got != MaxPending {
		t.Errorf("Len after overflow = %d; want %d (bounded)", got, MaxPending)
	}
	if _, ok, _ := s.Take(context.Background(), "s-0"); ok {
		t.Errorf("oldest entry s-0 survived the global cap")
	}
	if _, ok, _ := s.Take(context.Background(), "overflow"); !ok {
		t.Errorf("newest entry rejected; want oldest evicted instead")
	}
	if _, ok, _ := s.Take(context.Background(), "s-1"); !ok {
		t.Errorf("s-1 evicted; only the single oldest entry should go")
	}
}

func TestPendingStoreOverwriteSameKeyDoesNotGrow(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	exp := now.Add(10 * time.Minute)

	for i := 0; i < MaxPendingPerUser*2; i++ {
		s.Put(context.Background(), "same-key", PendingInstall{UserULID: "u1", Next: fmt.Sprintf("/n%d", i), ExpiresAt: exp})
	}
	if got, _ := s.Len(context.Background()); got != 1 {
		t.Fatalf("Len = %d; want 1", got)
	}
	got, ok, _ := s.Take(context.Background(), "same-key")
	if !ok {
		t.Fatal("Take(same-key): missing")
	}
	if want := fmt.Sprintf("/n%d", MaxPendingPerUser*2-1); got.Next != want {
		t.Errorf("Next = %q; want %q (last write wins)", got.Next, want)
	}
}
