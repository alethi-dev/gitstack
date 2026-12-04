package readygate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// fakeClock drives a gate's now and sleep: a sleep advances the clock at
// once, so backoffs and the alert's minutes pass without waiting.
type fakeClock struct {
	mu  sync.Mutex
	t   time.Time
	log []time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.log = append(c.log, d)
	c.mu.Unlock()
	return true
}

func newTestGate(c *fakeClock) *Gate {
	g := New()
	g.now, g.sleep = c.now, c.sleep
	g.since = c.now()
	return g
}

// Prepare steps run before boot steps, each in the order added, and the
// gate opens once all have run.
func TestRunOrdersStepsAndOpens(t *testing.T) {
	g := newTestGate(&fakeClock{t: time.Unix(0, 0)})
	var ran []string
	add := func(add func(string, func(context.Context) error), name string) {
		add(name, func(context.Context) error { ran = append(ran, name); return nil })
	}
	add(g.Boot, "sessions")
	add(g.Prepare, "database")
	add(g.Boot, "admins")
	add(g.Prepare, "audit")
	if g.Ready() {
		t.Fatal("gate open before Run")
	}
	g.Run(context.Background())
	if want := []string{"database", "audit", "sessions", "admins"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %v; want %v", ran, want)
	}
	if st := g.Status(); !g.Ready() || !st.Ready || st.WaitingOn != "" {
		t.Fatalf("after Run: ready %v, status %+v; want open", g.Ready(), st)
	}
}

// A failing step is retried with a doubling backoff capped at 30 seconds,
// the gate reports it while it fails, and the steps after it wait. A step
// that succeeded is not run again.
func TestRunRetriesAFailingStep(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	g := newTestGate(clock)
	dbRuns, bootRuns := 0, 0
	down := errors.New("connection refused")
	g.Prepare("database", func(context.Context) error { dbRuns++; return nil })
	g.Boot("sessions", func(context.Context) error {
		bootRuns++
		if bootRuns <= 7 {
			if st := g.Status(); bootRuns > 1 && (st.WaitingOn != "sessions" || !errors.Is(st.Err, down)) {
				t.Errorf("status while failing = %+v; want waiting on sessions with its error", st)
			}
			return down
		}
		return nil
	})
	select {
	case <-g.Failed():
		t.Fatal("Failed closed before any step failed")
	default:
	}
	g.Run(context.Background())
	select {
	case <-g.Failed():
	default:
		t.Fatal("Failed not closed after a step failed")
	}
	if dbRuns != 1 || bootRuns != 8 || !g.Ready() {
		t.Fatalf("database ran %d, sessions %d, ready %v; want 1, 8, true", dbRuns, bootRuns, g.Ready())
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	var backoffs []time.Duration
	clock.mu.Lock()
	for _, d := range clock.log {
		if d != alertEvery {
			backoffs = append(backoffs, d)
		}
	}
	clock.mu.Unlock()
	if !slices.Equal(backoffs, want) {
		t.Fatalf("backoffs %v; want %v", backoffs, want)
	}
}

// A step that waits on an operator (Waiting) is tried again every second,
// with no backoff, and the gate reports its error while it waits.
func TestRunPollsAWaitingStep(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	g := newTestGate(clock)
	awaiting := errors.New("awaiting the import")
	runs := 0
	g.Prepare("import", func(context.Context) error {
		runs++
		if runs <= 40 {
			if st := g.Status(); runs > 1 && !errors.Is(st.Err, awaiting) {
				t.Errorf("status while waiting = %+v; want its error", st)
			}
			return Waiting(fmt.Errorf("step: %w", awaiting))
		}
		return nil
	})
	g.Run(context.Background())
	if !g.Ready() || runs != 41 {
		t.Fatalf("ran %d, ready %v; want 41, true", runs, g.Ready())
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	for _, d := range clock.log {
		if d != alertEvery && d != waitingPoll {
			t.Fatalf("waited %s between attempts; want %s every time", d, waitingPoll)
		}
	}
}

// While the gate is closed every request but the health check gets a 503
// with a Retry-After, JSON on the API; once it opens they all pass.
func TestWrapHoldsRequestsUntilReady(t *testing.T) {
	g := New()
	started, release := make(chan struct{}), make(chan struct{})
	g.Prepare("database", func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	})
	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	serve := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	done := make(chan struct{})
	go func() { g.Run(context.Background()); close(done) }()
	<-started

	for _, path := range []string{"/", "/alice/site", "/api/v1/repos", "/alice/site.git/info/refs"} {
		rec := serve(path)
		if rec.Header().Get(protocol.HeaderServer) != buildinfo.Version {
			t.Fatalf("closed gate %s: %s = %q; want the build", path, protocol.HeaderServer, rec.Header().Get(protocol.HeaderServer))
		}
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != retryAfter {
			t.Fatalf("closed gate %s: %d, Retry-After %q; want 503 and %s", path, rec.Code, rec.Header().Get("Retry-After"), retryAfter)
		}
	}
	if ct := serve("/api/v1/repos").Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("closed gate API content type %q; want JSON", ct)
	}
	if rec := serve(healthPath); rec.Code != http.StatusTeapot {
		t.Fatalf("closed gate health: %d; want it passed through", rec.Code)
	}
	if st := g.Status(); st.Ready || st.WaitingOn != "database" {
		t.Fatalf("closed status %+v; want waiting on database", st)
	}

	close(release)
	<-done
	if rec := serve("/alice/site"); rec.Code != http.StatusTeapot {
		t.Fatalf("open gate: %d; want the request passed through", rec.Code)
	}
}

// A gate closed past five minutes logs an error each minute; the alert
// stops once the gate opens.
func TestAlertAfterFiveMinutes(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	g := newTestGate(clock)
	g.setWaiting("database", errors.New("down"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	minutes := 0
	g.sleep = func(ctx context.Context, d time.Duration) bool {
		minutes++
		if minutes > 7 {
			return false
		}
		return clock.sleep(ctx, d)
	}
	var buf bytes.Buffer
	prev := log.L()
	log.Set(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { log.Set(prev) })
	g.alert(ctx) // minutes 1 to 7; returns when sleep refuses
	var errorsLogged []int
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec struct {
			Level   string `json:"level"`
			Step    string `json:"step"`
			Minutes int    `json:"closed_minutes"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec.Level != "ERROR" || rec.Step != "database" {
			t.Fatalf("log line %q; want an error naming the step", line)
		}
		errorsLogged = append(errorsLogged, rec.Minutes)
	}
	if want := []int{5, 6, 7}; !slices.Equal(errorsLogged, want) {
		t.Fatalf("errors logged at minutes %v; want %v", errorsLogged, want)
	}
}

// An open gate is warm once every warm-up has called done; a gate with no
// warm-ups is warm as soon as it opens. Status names a warm-up still
// running.
func TestWarmUpsHoldWarmUntilDone(t *testing.T) {
	g := newTestGate(&fakeClock{t: time.Unix(0, 0)})
	caches := g.WarmUp("repo caches")
	other := g.WarmUp("other")
	g.Run(context.Background())
	if st := g.Status(); !st.Ready || st.Warm || st.Warming != "repo caches" {
		t.Fatalf("open gate with warm-ups running: %+v; want ready, not warm, warming repo caches", st)
	}
	caches()
	caches() // a second call does nothing
	if st := g.Status(); st.Warm || st.Warming != "other" {
		t.Fatalf("one warm-up left: %+v; want not warm, warming other", st)
	}
	other()
	select {
	case <-g.Warm():
	case <-time.After(5 * time.Second):
		t.Fatal("Warm did not close after every warm-up was done")
	}
	if st := g.Status(); !st.Warm || st.Warming != "" {
		t.Fatalf("warm gate: %+v", st)
	}

	bare := newTestGate(&fakeClock{t: time.Unix(0, 0)})
	if bare.Status().Warm {
		t.Fatal("a closed gate reports warm")
	}
	bare.Run(context.Background())
	if !bare.Status().Warm {
		t.Fatal("an open gate with no warm-ups is not warm")
	}
}

// A warm-up that has not finished warmCap after the gate opened stops
// holding it: the server reports ready rather than fail the deploy.
func TestWarmUpCap(t *testing.T) {
	g := newTestGate(&fakeClock{t: time.Unix(0, 0)})
	fire := make(chan time.Time)
	var asked time.Duration
	var mu sync.Mutex
	g.warmTimer = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		asked = d
		mu.Unlock()
		return fire
	}
	g.WarmUp("repo caches")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.Run(ctx)
	if g.Status().Warm {
		t.Fatal("warm before the warm-up or the cap")
	}
	fire <- time.Time{}
	select {
	case <-g.Warm():
	case <-time.After(5 * time.Second):
		t.Fatal("Warm did not close at the cap")
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != warmCap {
		t.Fatalf("cap timer = %v; want %v", asked, warmCap)
	}
}

// The ready check passes the closed gate, as the health check does.
func TestWrapLetsTheReadyCheckThrough(t *testing.T) {
	g := newTestGate(&fakeClock{t: time.Unix(0, 0)})
	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	for path, want := range map[string]int{"/api/v1/ready": http.StatusTeapot, "/api/v1/health": http.StatusTeapot, "/api/v1/me": http.StatusServiceUnavailable} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("closed gate %s = %d; want %d", path, rec.Code, want)
		}
	}
}
