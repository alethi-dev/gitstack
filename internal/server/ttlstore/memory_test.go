package ttlstore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

var ctx = context.Background()

// get, take and count call the store and fail the test binary on an
// error, which Memory never returns.
func get[V any](s Store[V], k string) (V, bool) {
	v, ok, err := s.Get(ctx, k)
	if err != nil {
		panic(err)
	}
	return v, ok
}

func take[V any](s Store[V], k string) (V, bool) {
	v, ok, err := s.Take(ctx, k)
	if err != nil {
		panic(err)
	}
	return v, ok
}

func count[V any](s Store[V]) int {
	n, err := s.Len(ctx)
	if err != nil {
		panic(err)
	}
	return n
}

// clock is a controllable time source.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newClock() *clock { return &clock{now: t0} }

func TestGetExpiresAtDeadline(t *testing.T) {
	c := newClock()
	m := NewMemory(c.Now, Options[string]{})
	if err := m.Put(ctx, "k", "v", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	c.now = t0.Add(time.Minute - time.Nanosecond)
	if v, ok := get(m, "k"); !ok || v != "v" {
		t.Fatalf("Get just before expiry = %q, %v; want v, true", v, ok)
	}
	c.now = t0.Add(time.Minute)
	if _, ok := get(m, "k"); ok {
		t.Fatal("Get at expiry: ok=true; want the entry expired")
	}
	if n := count(m); n != 0 {
		t.Errorf("Len after expired Get = %d; want the entry removed", n)
	}
}

func TestPutOverwritesValueAndExpiry(t *testing.T) {
	c := newClock()
	m := NewMemory(c.Now, Options[string]{})
	m.Put(ctx, "k", "old", t0.Add(time.Minute))
	m.Put(ctx, "k", "new", t0.Add(time.Hour))

	c.now = t0.Add(30 * time.Minute)
	v, ok := get(m, "k")
	if !ok || v != "new" {
		t.Fatalf("Get after overwrite = %q, %v; want new, true (new expiry applies)", v, ok)
	}
	if n := count(m); n != 1 {
		t.Errorf("Len = %d; want 1", n)
	}
}

func TestTakeIsSingleUse(t *testing.T) {
	m := NewMemory(newClock().Now, Options[string]{})
	m.Put(ctx, "k", "v", t0.Add(time.Minute))
	if v, ok := take(m, "k"); !ok || v != "v" {
		t.Fatalf("Take = %q, %v; want v, true", v, ok)
	}
	if _, ok := take(m, "k"); ok {
		t.Fatal("second Take: ok=true; want deleted")
	}
	if _, ok := get(m, "k"); ok {
		t.Fatal("Get after Take: ok=true; want deleted")
	}
}

func TestUpdateCreatesModifiesAndDeletes(t *testing.T) {
	m := NewMemory(newClock().Now, Options[int]{})
	incr := func(v int, ok bool) (int, time.Time, bool) {
		return v + 1, t0.Add(time.Minute), true
	}
	for range 3 {
		if err := m.Update(ctx, "n", incr); err != nil {
			t.Fatal(err)
		}
	}
	if v, _ := get(m, "n"); v != 3 {
		t.Fatalf("after three increments = %d; want 3", v)
	}

	var sawOK bool
	m.Update(ctx, "n", func(v int, ok bool) (int, time.Time, bool) {
		sawOK = ok
		return 0, time.Time{}, false
	})
	if !sawOK {
		t.Error("Update fn saw ok=false for a live entry")
	}
	if _, ok := get(m, "n"); ok {
		t.Fatal("entry survived keep=false; want deleted")
	}

	// keep=false on a missing key is a no-op, not a create.
	m.Update(ctx, "missing", func(int, bool) (int, time.Time, bool) { return 1, t0.Add(time.Minute), false })
	if n := count(m); n != 0 {
		t.Errorf("Len = %d; want 0", n)
	}
}

func TestUpdateSeesExpiredEntryAsMissing(t *testing.T) {
	c := newClock()
	m := NewMemory(c.Now, Options[int]{})
	m.Put(ctx, "n", 41, t0.Add(time.Minute))
	c.now = t0.Add(time.Minute)
	m.Update(ctx, "n", func(v int, ok bool) (int, time.Time, bool) {
		if ok || v != 0 {
			t.Errorf("fn got %d, %v for an expired entry; want 0, false", v, ok)
		}
		return 1, c.now.Add(time.Minute), true
	})
	if v, _ := get(m, "n"); v != 1 {
		t.Errorf("value = %d; want the fresh 1", v)
	}
}

func TestSweepRemovesOnlyExpiredAndReportsThem(t *testing.T) {
	c := newClock()
	var gone []string
	m := NewMemory(c.Now, Options[string]{OnExpire: func(k, v string) { gone = append(gone, k+"="+v) }})
	m.Put(ctx, "short", "a", t0.Add(time.Minute))
	m.Put(ctx, "long", "b", t0.Add(time.Hour))

	c.now = t0.Add(5 * time.Minute)
	m.Sweep(ctx)
	if n := count(m); n != 1 {
		t.Fatalf("Len after sweep = %d; want 1", n)
	}
	if _, ok := get(m, "long"); !ok {
		t.Error("live entry swept")
	}
	if len(gone) != 1 || gone[0] != "short=a" {
		t.Errorf("OnExpire saw %v; want [short=a]", gone)
	}
}

func TestOnExpireNotCalledForTakeOrDelete(t *testing.T) {
	calls := 0
	m := NewMemory(newClock().Now, Options[int]{OnExpire: func(string, int) { calls++ }})
	m.Put(ctx, "a", 1, t0.Add(time.Minute))
	m.Put(ctx, "b", 2, t0.Add(time.Minute))
	take(m, "a")
	m.Update(ctx, "b", func(int, bool) (int, time.Time, bool) { return 0, time.Time{}, false })
	if calls != 0 {
		t.Errorf("OnExpire called %d times for live removals; want 0", calls)
	}
}

func TestOnExpireMayCallStore(t *testing.T) {
	// OnExpire runs after the lock is released, so it can use the store.
	c := newClock()
	var m *Memory[int]
	m = NewMemory(c.Now, Options[int]{OnExpire: func(string, int) { count(m) }})
	m.Put(ctx, "a", 1, t0.Add(time.Minute))
	c.now = t0.Add(time.Hour)
	done := make(chan struct{})
	go func() { m.Sweep(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Sweep deadlocked calling OnExpire")
	}
}

func TestMaxKeysRefusesNewKeys(t *testing.T) {
	m := NewMemory(newClock().Now, Options[int]{MaxKeys: 2})
	m.Put(ctx, "a", 1, t0.Add(time.Minute))
	m.Put(ctx, "b", 2, t0.Add(time.Minute))
	if err := m.Put(ctx, "c", 3, t0.Add(time.Minute)); !errors.Is(err, ErrFull) {
		t.Fatalf("Put past the cap = %v; want ErrFull", err)
	}
	if err := m.Update(ctx, "c", func(int, bool) (int, time.Time, bool) { return 3, t0.Add(time.Minute), true }); !errors.Is(err, ErrFull) {
		t.Fatalf("Update past the cap = %v; want ErrFull", err)
	}
	// Overwriting an existing key never counts against the cap.
	if err := m.Put(ctx, "a", 10, t0.Add(time.Minute)); err != nil {
		t.Fatalf("overwrite at the cap = %v; want nil", err)
	}
}

func TestMaxKeysReclaimsExpiredBeforeRefusing(t *testing.T) {
	c := newClock()
	var gone []string
	m := NewMemory(c.Now, Options[int]{MaxKeys: 2, OnExpire: func(k string, _ int) { gone = append(gone, k) }})
	m.Put(ctx, "a", 1, t0.Add(time.Minute))
	m.Put(ctx, "b", 2, t0.Add(time.Hour))
	c.now = t0.Add(2 * time.Minute)
	if err := m.Put(ctx, "c", 3, t0.Add(time.Hour)); err != nil {
		t.Fatalf("Put with an expired entry to reclaim = %v; want nil", err)
	}
	if len(gone) != 1 || gone[0] != "a" {
		t.Errorf("OnExpire saw %v; want [a]", gone)
	}
}

func TestMaxKeysEvictsLeastRecentlyWritten(t *testing.T) {
	m := NewMemory(newClock().Now, Options[int]{MaxKeys: 3, EvictOldest: true})
	m.Put(ctx, "a", 1, t0.Add(time.Minute))
	m.Put(ctx, "b", 2, t0.Add(time.Minute))
	m.Put(ctx, "c", 3, t0.Add(time.Minute))
	// Rewriting a makes b the least recently written.
	m.Put(ctx, "a", 1, t0.Add(time.Minute))
	if err := m.Put(ctx, "d", 4, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := count(m); n != 3 {
		t.Fatalf("Len = %d; want 3", n)
	}
	for k, want := range map[string]bool{"a": true, "b": false, "c": true, "d": true} {
		if _, ok := get(m, k); ok != want {
			t.Errorf("Get(%s) ok = %v; want %v", k, ok, want)
		}
	}
}

func TestMaxPerGroupEvictsWithinGroup(t *testing.T) {
	type pending struct{ user string }
	m := NewMemory(newClock().Now, Options[pending]{
		Group:       func(p pending) string { return p.user },
		MaxPerGroup: 2,
	})
	m.Put(ctx, "other", pending{"u2"}, t0.Add(time.Minute))
	for i := range 4 {
		m.Put(ctx, fmt.Sprintf("u1-%d", i), pending{"u1"}, t0.Add(time.Minute))
	}
	for k, want := range map[string]bool{"u1-0": false, "u1-1": false, "u1-2": true, "u1-3": true, "other": true} {
		if _, ok := get(m, k); ok != want {
			t.Errorf("Get(%s) ok = %v; want %v", k, ok, want)
		}
	}
}

func TestGroupIndexFollowsRemovals(t *testing.T) {
	type pending struct{ user string }
	c := newClock()
	m := NewMemory(c.Now, Options[pending]{
		Group:       func(p pending) string { return p.user },
		MaxPerGroup: 2,
	})
	// Taken, expired and moved entries leave the group, so they no longer
	// count against its cap.
	m.Put(ctx, "taken", pending{"u1"}, t0.Add(time.Hour))
	m.Put(ctx, "expiring", pending{"u1"}, t0.Add(time.Minute))
	take(m, "taken")
	c.now = t0.Add(2 * time.Minute)
	get(m, "expiring")
	m.Put(ctx, "moved", pending{"u1"}, t0.Add(time.Hour))
	m.Put(ctx, "moved", pending{"u2"}, t0.Add(time.Hour))
	m.Put(ctx, "a", pending{"u1"}, t0.Add(time.Hour))
	m.Put(ctx, "b", pending{"u1"}, t0.Add(time.Hour))
	for k, want := range map[string]bool{"a": true, "b": true, "moved": true} {
		if _, ok := get(m, k); ok != want {
			t.Errorf("Get(%s) ok = %v; want %v", k, ok, want)
		}
	}
	if n := len(m.groups); n != 2 {
		t.Errorf("group index holds %d groups; want 2 (u1, u2)", n)
	}
	take(m, "moved")
	if _, ok := m.groups["u2"]; ok {
		t.Error("an emptied group stays in the index")
	}
}

func TestFullStoreSweepsAtMostOnceASecond(t *testing.T) {
	c := newClock()
	m := NewMemory(c.Now, Options[int]{MaxKeys: 2})
	m.Put(ctx, "a", 1, t0.Add(500*time.Millisecond))
	m.Put(ctx, "b", 2, t0.Add(time.Hour))
	if err := m.Put(ctx, "c", 3, t0.Add(time.Hour)); err != ErrFull {
		t.Fatalf("Put at the cap = %v; want ErrFull", err)
	}
	// a has expired, but the store swept less than a second ago.
	c.now = t0.Add(600 * time.Millisecond)
	if err := m.Put(ctx, "c", 3, t0.Add(time.Hour)); err != ErrFull {
		t.Fatalf("Put within a second of the last sweep = %v; want ErrFull", err)
	}
	c.now = t0.Add(1100 * time.Millisecond)
	if err := m.Put(ctx, "c", 3, t0.Add(time.Hour)); err != nil {
		t.Fatalf("Put a second later = %v; want the expired entry reclaimed", err)
	}
}

func TestOnGroupEvictReportsCapEvictionsOnly(t *testing.T) {
	type pending struct{ user string }
	c := newClock()
	var evicted, expiredKeys []string
	m := NewMemory(c.Now, Options[pending]{
		Group:        func(p pending) string { return p.user },
		MaxPerGroup:  2,
		OnGroupEvict: func(k string, _ pending) { evicted = append(evicted, k) },
		OnExpire:     func(k string, _ pending) { expiredKeys = append(expiredKeys, k) },
	})
	m.Put(ctx, "a", pending{"u1"}, t0.Add(time.Hour))
	m.Put(ctx, "b", pending{"u1"}, t0.Add(time.Hour))
	m.Put(ctx, "c", pending{"u1"}, t0.Add(time.Hour)) // evicts a
	m.Put(ctx, "short", pending{"u2"}, t0.Add(time.Minute))
	c.now = t0.Add(2 * time.Minute)
	m.Sweep(ctx) // expires short
	if len(evicted) != 1 || evicted[0] != "a" {
		t.Errorf("OnGroupEvict saw %v; want [a]", evicted)
	}
	if len(expiredKeys) != 1 || expiredKeys[0] != "short" {
		t.Errorf("OnExpire saw %v; want [short]", expiredKeys)
	}
}
