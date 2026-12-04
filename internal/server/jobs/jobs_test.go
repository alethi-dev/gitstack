package jobs

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// manualTicker replaces time.NewTicker: the test fires ticks by hand and
// sees the interval the runner asked for and when it stopped the ticker.
type manualTicker struct {
	interval chan time.Duration
	c        chan time.Time
	stopped  chan struct{}
}

func newManual(l *Local) *manualTicker {
	m := &manualTicker{
		interval: make(chan time.Duration, 1),
		c:        make(chan time.Time),
		stopped:  make(chan struct{}),
	}
	l.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		m.interval <- d
		return m.c, func() { close(m.stopped) }
	}
	return m
}

const wait = 5 * time.Second

// runs returns a Run func that reports each call on the returned channel.
func runs() (func(context.Context), chan struct{}) {
	ch := make(chan struct{}, 16)
	return func(context.Context) { ch <- struct{}{} }, ch
}

func expectRun(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(wait):
		t.Fatalf("%s: job did not run", what)
	}
}

func expectNoRun(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s: job ran; want no run", what)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestIntervalJobRunsOnEachTick(t *testing.T) {
	l := NewLocal()
	m := newManual(l)
	run, ran := runs()
	ctx := t.Context()

	l.Start(ctx, Job{Name: "j", Scope: Cluster, Interval: time.Minute, Run: run})
	if d := <-m.interval; d != time.Minute {
		t.Fatalf("ticker interval = %v; want 1m", d)
	}
	expectNoRun(t, ran, "before the first tick")
	for range 3 {
		m.c <- time.Now()
		expectRun(t, ran, "tick")
	}
	expectNoRun(t, ran, "after the last tick")
}

func TestImmediateRunsBeforeFirstTick(t *testing.T) {
	l := NewLocal()
	m := newManual(l)
	run, ran := runs()
	ctx := t.Context()

	l.Start(ctx, Job{Name: "j", Scope: Cluster, Interval: time.Hour, Immediate: true, Run: run})
	expectRun(t, ran, "at start")
	<-m.interval
	expectNoRun(t, ran, "between start and the first tick")
	m.c <- time.Now()
	expectRun(t, ran, "first tick")
}

// A job with First runs once after that wait, then on the interval's
// ticker, which starts only after that first run.
func TestFirstRunsAfterItsWaitThenOnTheInterval(t *testing.T) {
	l := NewLocal()
	m := newManual(l)
	firstWait := make(chan time.Duration, 1)
	fire := make(chan time.Time)
	l.newTimer = func(d time.Duration) (<-chan time.Time, func()) {
		firstWait <- d
		return fire, func() {}
	}
	run, ran := runs()
	l.Start(t.Context(), Job{Name: "j", Scope: Cluster, Interval: time.Hour, First: 5 * time.Minute, Run: run})
	if d := <-firstWait; d != 5*time.Minute {
		t.Fatalf("first wait = %v; want 5m", d)
	}
	expectNoRun(t, ran, "before the first wait ends")
	select {
	case d := <-m.interval:
		t.Fatalf("the %v ticker started before the first run", d)
	default:
	}
	fire <- time.Now()
	expectRun(t, ran, "after the first wait")
	if d := <-m.interval; d != time.Hour {
		t.Fatalf("ticker interval = %v; want 1h", d)
	}
	expectNoRun(t, ran, "between the first run and the first tick")
	m.c <- time.Now()
	expectRun(t, ran, "first tick")
}

// A wake during the first wait runs the job then.
func TestWakeEndsTheFirstWait(t *testing.T) {
	l := NewLocal()
	newManual(l)
	l.newTimer = func(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }
	run, ran := runs()
	wake := make(chan struct{})
	l.Start(t.Context(), Job{Name: "j", Scope: Cluster, Interval: time.Hour, First: time.Hour, Wake: wake, Run: run})
	wake <- struct{}{}
	expectRun(t, ran, "wake in the first wait")
}

func TestWakeRunsEarly(t *testing.T) {
	l := NewLocal()
	m := newManual(l)
	run, ran := runs()
	wake := make(chan struct{})
	ctx := t.Context()

	l.Start(ctx, Job{Name: "j", Scope: Cluster, Interval: time.Hour, Wake: wake, Run: run})
	<-m.interval
	wake <- struct{}{}
	expectRun(t, ran, "wake")
}

func TestCancelStopsJob(t *testing.T) {
	l := NewLocal()
	m := newManual(l)
	run, ran := runs()
	ctx, cancel := context.WithCancel(t.Context())

	l.Start(ctx, Job{Name: "j", Scope: Cluster, Interval: time.Minute, Run: run})
	<-m.interval
	m.c <- time.Now()
	expectRun(t, ran, "tick before cancel")

	cancel()
	select {
	case <-m.stopped:
	case <-time.After(wait):
		t.Fatal("job goroutine did not exit (ticker never stopped) after cancel")
	}
	// The loop is gone: nothing receives a tick any more.
	select {
	case m.c <- time.Now():
		t.Fatal("a tick was received after cancel")
	case <-time.After(20 * time.Millisecond):
	}
	expectNoRun(t, ran, "after cancel")
}

func TestNothingRunsWhenStartedCanceled(t *testing.T) {
	l := NewLocal()
	run, ran := runs()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	l.Start(ctx, Job{Name: "once", Scope: Cluster, Run: run})
	l.Start(ctx, Job{Name: "now", Scope: Cluster, Interval: time.Hour, Immediate: true, Run: run})
	expectNoRun(t, ran, "canceled context")
}

func TestOneShotRunsOnceWithoutTicker(t *testing.T) {
	l := NewLocal()
	l.newTicker = func(time.Duration) (<-chan time.Time, func()) {
		t.Error("one-shot job created a ticker")
		return nil, func() {}
	}
	run, ran := runs()
	l.Start(t.Context(), Job{Name: "once", Scope: Cluster, Run: run})
	expectRun(t, ran, "one-shot")
	expectNoRun(t, ran, "after the one-shot")
}

func TestAPassKnowsItIsInAJob(t *testing.T) {
	if _, ok := InJob(t.Context()); ok {
		t.Fatal("a plain context reports a job")
	}
	got := make(chan string, 1)
	l := NewLocal()
	l.Start(t.Context(), Job{Name: "marked", Scope: PerServer, Run: func(ctx context.Context) {
		name, ok := InJob(ctx)
		if !ok {
			name = "<none>"
		}
		got <- name
	}})
	select {
	case name := <-got:
		if name != "marked" {
			t.Fatalf("InJob in the pass = %q, want marked", name)
		}
	case <-time.After(wait):
		t.Fatal("job did not run")
	}
}

func TestRealTickerRepeats(t *testing.T) {
	l := NewLocal()
	run, ran := runs()
	ctx := t.Context()
	l.Start(ctx, Job{Name: "j", Scope: PerServer, Interval: time.Millisecond, Run: run})
	expectRun(t, ran, "first tick")
	expectRun(t, ran, "second tick")
}

func TestEveryScopeRunsInProcess(t *testing.T) {
	l := NewLocal()
	run, ran := runs()
	for _, sc := range []Scope{Cluster, PerRepo, PerServer} {
		l.Start(t.Context(), Job{Name: "j" + string(rune('0'+sc)), Scope: sc, Run: run})
		expectRun(t, ran, "scope")
	}
}

func TestStartRejectsInvalidJobs(t *testing.T) {
	noop := func(context.Context) {}
	cases := []struct {
		name string
		job  Job
		want string
	}{
		{"no scope", Job{Name: "j", Run: noop}, "declares no scope"},
		{"unknown scope", Job{Name: "j", Scope: PerServer + 1, Run: noop}, "declares no scope"},
		{"no name", Job{Scope: Cluster, Run: noop}, "no name"},
		{"no run", Job{Name: "j", Scope: Cluster}, "no Run"},
		{"negative interval", Job{Name: "j", Scope: Cluster, Interval: -time.Second, Run: noop}, "negative interval"},
		{"one-shot wake", Job{Name: "j", Scope: Cluster, Wake: make(chan struct{}), Run: noop}, "cannot take a Wake"},
		{"negative first", Job{Name: "j", Scope: Cluster, Interval: time.Hour, First: -time.Second, Run: noop}, "negative first wait"},
		{"first with immediate", Job{Name: "j", Scope: Cluster, Interval: time.Hour, First: time.Minute, Immediate: true, Run: noop}, "sets First"},
		{"one-shot first", Job{Name: "j", Scope: Cluster, First: time.Minute, Run: noop}, "sets First"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := panicMessage(func() { NewLocal().Start(t.Context(), tc.job) })
			if !strings.Contains(msg, tc.want) {
				t.Errorf("panic = %q; want it to mention %q", msg, tc.want)
			}
		})
	}
}

func TestStartRejectsDuplicateName(t *testing.T) {
	l := NewLocal()
	ctx := t.Context()
	j := Job{Name: "sweep", Scope: Cluster, Interval: time.Hour, Run: func(context.Context) {}}
	l.Start(ctx, j)
	if msg := panicMessage(func() { l.Start(ctx, j) }); !strings.Contains(msg, "started twice") {
		t.Errorf("second Start panic = %q; want started twice", msg)
	}
}

func panicMessage(f func()) (msg string) {
	defer func() {
		switch r := recover().(type) {
		case nil:
			msg = "<no panic>"
		case error:
			msg = r.Error()
		case string:
			msg = r
		}
	}()
	f()
	return
}

// A runner that waits for the ready gate runs no job, Immediate ones
// included, until the gate opens.
func TestWaitForHoldsJobsUntilReady(t *testing.T) {
	ready := make(chan struct{})
	l := NewLocal().WaitFor(ready)
	run, ran := runs()
	l.Start(t.Context(), Job{Name: "j", Scope: Cluster, Immediate: true, Interval: time.Hour, Run: run})
	expectNoRun(t, ran, "before the gate opens")
	close(ready)
	expectRun(t, ran, "once the gate opens")
}

// A pass that panics is logged with the job's name, at error level, and
// the job keeps running on its schedule.
func TestPanickingPassIsLoggedAndTheJobKeepsRunning(t *testing.T) {
	var buf safeBuffer
	prev := log.L()
	log.Set(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { log.Set(prev) })

	l := NewLocal()
	m := newManual(l)
	ran := make(chan struct{}, 16)
	passes := 0
	l.Start(t.Context(), Job{Name: "flaky", Scope: PerServer, Interval: time.Minute, Immediate: true, Run: func(context.Context) {
		passes++
		ran <- struct{}{}
		if passes == 1 {
			panic("boom")
		}
	}})
	<-m.interval
	expectRun(t, ran, "the immediate pass, which panics")
	m.c <- time.Now()
	expectRun(t, ran, "the next tick after the panic")
	out := buf.String()
	for _, want := range []string{"level=ERROR", `msg="job panicked"`, "job=flaky", "panic=boom"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log = %q; want it to carry %s", out, want)
		}
	}
}

// safeBuffer is a bytes.Buffer the job's goroutine can write while the
// test reads.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A pass that panics logs its error with the job's context, so the error
// lines counted for the usage ping (errcount, through log.OnError) name
// the job.
func TestRunOncePanicLogsInTheJobsContext(t *testing.T) {
	var names []string
	log.OnError(func(ctx context.Context) {
		if name, ok := InJob(ctx); ok {
			names = append(names, name)
		}
	})
	t.Cleanup(func() { log.OnError(nil) })
	runOnce(context.Background(), Job{Name: "boom", Scope: PerServer, Run: func(context.Context) { panic("x") }})
	if !slices.Equal(names, []string{"boom"}) {
		t.Errorf("error lines heard in jobs = %v; want boom's", names)
	}
}
