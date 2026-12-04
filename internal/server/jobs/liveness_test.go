package jobs

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

// fakeClock is Local.now under the test's hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// A pass that runs past StuckAfter makes its job stuck in the reading,
// and stops counting once it returns; a one-shot job is never stuck,
// however long it waits; a pass that panics counts.
func TestLivenessShowsAStuckPass(t *testing.T) {
	l := NewLocal()
	newManual(l)
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	l.now = clock.now
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started, release := make(chan struct{}), make(chan struct{})
	l.Start(ctx, Job{Name: "minutely", Scope: PerServer, Interval: time.Minute, Immediate: true, Run: func(context.Context) {
		close(started)
		<-release
	}})
	oneShot := make(chan struct{})
	l.Start(ctx, Job{Name: "waits", Scope: PerServer, Run: func(context.Context) {
		close(oneShot)
		<-ctx.Done()
	}})
	<-started
	<-oneShot

	lv := l.Liveness()
	if lv.Jobs != 2 || lv.Running != 2 || len(lv.Stuck) != 0 || lv.Longest != 0 {
		t.Fatalf("at start: %+v; want 2 jobs running, none stuck", lv)
	}
	clock.add(StuckAfter(Job{Interval: time.Minute}) + time.Second)
	lv = l.Liveness()
	if !slices.Equal(lv.Stuck, []string{"minutely"}) {
		t.Fatalf("stuck = %v; want the minutely job only", lv.Stuck)
	}
	if lv.Longest < 15*time.Minute {
		t.Fatalf("longest running = %s; want past 15m", lv.Longest)
	}

	close(release)
	deadline := time.Now().Add(wait)
	for l.Liveness().Running != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if lv = l.Liveness(); lv.Running != 1 || len(lv.Stuck) != 0 {
		t.Fatalf("after the pass returned: %+v; want only the one-shot running", lv)
	}

	done := make(chan struct{})
	l.Start(ctx, Job{Name: "boom", Scope: PerServer, Run: func(context.Context) {
		defer close(done)
		panic("x")
	}})
	<-done
	for l.Liveness().PanicsTotal != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := l.Liveness().PanicsTotal; n != 1 {
		t.Fatalf("panics = %d, want 1", n)
	}
}

// StuckAfter is twice the interval, at least 15 minutes, and none for a
// one-shot job.
func TestStuckAfter(t *testing.T) {
	for _, c := range []struct {
		every, want time.Duration
	}{{0, 0}, {time.Minute, 15 * time.Minute}, {time.Hour, 2 * time.Hour}} {
		if got := StuckAfter(Job{Interval: c.every}); got != c.want {
			t.Errorf("StuckAfter(every %s) = %s, want %s", c.every, got, c.want)
		}
	}
}
