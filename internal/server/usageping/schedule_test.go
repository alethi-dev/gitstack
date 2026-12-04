package usageping

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// clock is a test clock the pinger reads.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// at is 2026-11-22 at hh:mm UTC, plus days.
func at(days, hh, mm int) time.Time {
	return time.Date(2026, 11, 22+days, hh, mm, 0, 0, time.UTC)
}

// rig is a pinger on its own database, a collector and a clock; the
// random time of day is always 06:00, and the opt-in is on.
type rig struct {
	sqlDB *sql.DB
	col   *collector
	clock *clock
	on    atomic.Bool
}

func newRig(t *testing.T, status int) *rig {
	t.Helper()
	r := &rig{sqlDB: dbtest.Open(t), col: newCollector(t, status), clock: &clock{t: at(0, 12, 0)}}
	r.on.Store(true)
	return r
}

func (r *rig) pinger() *Pinger {
	p := New(r.sqlDB, Options{
		URL:    r.col.url(),
		On:     func(context.Context) (bool, error) { return r.on.Load(), nil },
		Source: Source{InstanceID: func() string { return payload.InstanceID }, Users: count(3), Repos: count(5)},
		Client: r.col.srv.Client(),
	})
	p.SetClock(r.clock.now, func() time.Duration { return 6 * time.Hour })
	return p
}

func count(n int64) func(context.Context) (int64, error) {
	return func(context.Context) (int64, error) { return n, nil }
}

// pingsAt runs a pass at each time and returns how many requests the
// collector has seen after it.
func (r *rig) pingsAt(t *testing.T, p *Pinger, times ...time.Time) []int {
	t.Helper()
	var out []int
	for _, tm := range times {
		r.clock.set(tm)
		p.Pass(t.Context())
		out = append(out, len(r.col.got()))
	}
	return out
}

func captureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	var mu sync.Mutex
	prev := log.L()
	log.Set(slog.New(slog.NewTextHandler(writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(b)
	}), nil)))
	t.Cleanup(func() { log.Set(prev) })
	return &buf
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// The first ping comes at a random time in the 24 hours after the admin
// turns it on, then one a day at a random time of that day, each the
// payload Build makes.
func TestPingerSendsOnceADay(t *testing.T) {
	r := newRig(t, http.StatusNoContent)
	logs := captureLog(t)
	p := r.pinger()
	// Turned on at 12:00 on day 0: the first ping is at 18:00 (+6h).
	got := r.pingsAt(t, p,
		at(0, 12, 0), at(0, 17, 59), // not yet
		at(0, 18, 0), at(0, 18, 10), at(0, 23, 50), // the day's ping, once
		at(1, 5, 59), at(1, 6, 0), at(1, 23, 0), // day 1's at 06:00
		at(2, 6, 10), // day 2's
	)
	want := []int{0, 0, 1, 1, 1, 1, 2, 2, 3}
	if !slices.Equal(got, want) {
		t.Fatalf("requests after each pass = %v; want %v", got, want)
	}
	if body := string(r.col.got()[0].body); body != `{"instance_id":"`+payload.InstanceID+`","version":"`+buildinfo.Version+`","users":3,"repos":5}` {
		t.Errorf("body = %s", body)
	}
	if !strings.Contains(logs.String(), `level=INFO msg="usage ping sent"`) {
		t.Errorf("log = %q; want the send logged at info", logs.String())
	}
}

// A refused ping and one that times out are logged as warnings and not
// tried again that day.
func TestPingerFailureWaitsForTheNextDay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		hang   bool
		want   string
	}{
		{"refused", http.StatusTooManyRequests, false, "429"},
		{"timeout", http.StatusNoContent, true, "deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.hang {
				old := sendTimeout
				sendTimeout = 100 * time.Millisecond
				t.Cleanup(func() { sendTimeout = old })
			}
			r := newRig(t, tc.status)
			if tc.hang {
				r.col.hang = make(chan struct{})
				t.Cleanup(func() { close(r.col.hang) })
			}
			logs := captureLog(t)
			p := r.pinger()
			got := r.pingsAt(t, p, at(0, 12, 0), at(0, 18, 0), at(0, 18, 10), at(0, 23, 50), at(1, 6, 0))
			if want := []int{0, 1, 1, 1, 2}; !slices.Equal(got, want) {
				t.Fatalf("requests after each pass = %v; want %v", got, want)
			}
			out := logs.String()
			if !strings.Contains(out, `level=WARN msg="usage ping: not sent, the next is tomorrow's"`) || !strings.Contains(out, tc.want) {
				t.Errorf("log = %q; want a warning naming %s", out, tc.want)
			}
		})
	}
}

// With the ping off, nothing is sent and nothing is scheduled; turned on
// later, it starts then, and turned off again, it stops at once.
func TestPingerOffSendsNothing(t *testing.T) {
	r := newRig(t, http.StatusNoContent)
	r.on.Store(false)
	p := r.pinger()
	if got := r.pingsAt(t, p, at(0, 12, 0), at(1, 12, 0), at(5, 12, 0)); !slices.Equal(got, []int{0, 0, 0}) {
		t.Fatalf("requests while off = %v; want none", got)
	}
	var rows int
	if err := r.sqlDB.QueryRow(`SELECT count(*) FROM usage_ping`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("usage_ping rows while off = %d, %v; want none", rows, err)
	}
	r.on.Store(true)
	if got := r.pingsAt(t, p, at(6, 0, 0), at(6, 6, 0)); !slices.Equal(got, []int{0, 1}) {
		t.Fatalf("requests once on = %v; want the first at +6h", got)
	}
	r.on.Store(false)
	if got := r.pingsAt(t, p, at(7, 6, 0), at(8, 6, 0)); !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("requests after turning it off = %v; want no more", got)
	}
}

// A setting that cannot be read sends nothing.
func TestPingerUnreadableSettingSendsNothing(t *testing.T) {
	r := newRig(t, http.StatusNoContent)
	p := r.pinger()
	p.opts.On = func(context.Context) (bool, error) { return true, context.DeadlineExceeded }
	if got := r.pingsAt(t, p, at(0, 12, 0), at(1, 12, 0)); !slices.Equal(got, []int{0, 0}) {
		t.Fatalf("requests = %v; want none", got)
	}
}

// Several servers passing at once (a deploy runs two; a self-host may run
// more) send the day's ping once between them.
func TestPingerServersAtOnceSendOnce(t *testing.T) {
	r := newRig(t, http.StatusNoContent)
	servers := make([]*Pinger, 4)
	for i := range servers {
		servers[i] = r.pinger()
	}
	servers[0].Pass(t.Context()) // schedules 18:00
	for day := range 3 {
		r.clock.set(at(day, 18, 0))
		var sent atomic.Int32
		fns := make([]func(), 0, len(servers)*2)
		for _, s := range servers {
			for range 2 {
				fns = append(fns, func() {
					if s.Pass(t.Context()) {
						sent.Add(1)
					}
				})
			}
		}
		dbtest.Together(fns...)
		if n := sent.Load(); n != 1 {
			t.Fatalf("day %d: %d passes sent; want 1", day, n)
		}
	}
	if n := len(r.col.got()); n != 3 {
		t.Fatalf("collector saw %d pings over three days; want 3", n)
	}
}

func TestEnabled(t *testing.T) {
	for v, want := range map[string]bool{"on": true, "true": true, " ON ": true, "True": true, "off": false, "": false, "false": false, "1": false} {
		if got := Enabled(v); got != want {
			t.Errorf("Enabled(%q) = %v; want %v", v, got, want)
		}
	}
}
