package jobs

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// TestMain runs the package's tests with their app database (dbtest): the
// leased runner keeps its leases in it.
func TestMain(m *testing.M) { dbtest.Main(m) }

// server is one process's leased runner over the shared database, with
// short leases, and what its passes of the job did.
type server struct {
	runner *Leased
	leases *switchable
	ctx    context.Context
	stop   context.CancelFunc

	mu   sync.Mutex
	runs []time.Time
}

// switchable is a Leases whose database can be cut off: a holder that
// loses Postgres, or dies, renews nothing.
type switchable struct {
	Leases
	down atomic.Bool
	// hang makes a renewal wait for its context: a silent connection.
	hang atomic.Bool
}

func (s *switchable) Take(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	if s.hang.Load() {
		<-ctx.Done()
		return false, ctx.Err()
	}
	if s.down.Load() {
		return false, errors.New("database unreachable")
	}
	return s.Leases.Take(ctx, name, holder, ttl)
}

// The tests' leases: a TTL well past the renewals, so a busy machine's
// late renewal does not lose one, and a hand-over by release is told from
// one by expiry.
const (
	testTTL   = 2 * time.Second
	testEvery = 200 * time.Millisecond
)

func newServer(t *testing.T, write *sql.DB, holder string) *server {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	lv := &switchable{Leases: DBLeases(write)}
	r := NewLeased(NewLocal(), lv, holder)
	r.ttl, r.every = testTTL, testEvery
	return &server{runner: r, leases: lv, ctx: ctx, stop: cancel}
}

// start runs a cluster job of name on s, noting each pass.
func (s *server) start(name string, every time.Duration) {
	s.runner.Start(s.ctx, Job{Name: name, Scope: Cluster, Interval: every, Immediate: true, Run: func(context.Context) {
		s.mu.Lock()
		s.runs = append(s.runs, time.Now())
		s.mu.Unlock()
	}})
}

func (s *server) passes() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.runs...)
}

func waitUntil(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two servers start the same cluster job: it runs on one of them, and
// keeps running there.
func TestAClusterJobRunsOnOneServer(t *testing.T) {
	write := dbtest.Open(t)
	a, b := newServer(t, write, "a"), newServer(t, write, "b")
	a.start("sweep", 20*time.Millisecond)
	b.start("sweep", 20*time.Millisecond)
	time.Sleep(3 * testTTL)
	na, nb := len(a.passes()), len(b.passes())
	if (na == 0) == (nb == 0) {
		t.Fatalf("passes: a %d, b %d; want the job on exactly one server", na, nb)
	}
}

// The holder shuts down: it gives its lease up, and the other server takes
// the job at its next try, well before the lease would have expired.
func TestAClusterJobMovesWhenItsHolderStops(t *testing.T) {
	write := dbtest.Open(t)
	a := newServer(t, write, "a")
	a.start("sweep", 20*time.Millisecond)
	waitUntil(t, "a to run the job", 5*time.Second, func() bool { return len(a.passes()) > 0 })
	b := newServer(t, write, "b")
	b.start("sweep", 20*time.Millisecond)
	time.Sleep(testTTL)
	if n := len(b.passes()); n != 0 {
		t.Fatalf("b ran the job %d times while a held it", n)
	}
	a.stop()
	// Half the TTL: only the lease a gave up lets b in this soon.
	waitUntil(t, "b to take the job over", testTTL/2, func() bool { return len(b.passes()) > 0 })
	// A pass that began as a stopped may still note itself; none after.
	n := len(a.passes())
	time.Sleep(5 * testEvery)
	if len(a.passes()) != n {
		t.Error("a ran the job after it stopped")
	}
}

// The holder loses the database (or freezes, or dies without a word): it
// stops counting on its lease before the lease expires, and the other
// server takes the job once it has. Their passes never overlap in time.
func TestAClusterJobMovesWhenItsHolderGoesQuiet(t *testing.T) {
	write := dbtest.Open(t)
	a := newServer(t, write, "a")
	a.start("sweep", 20*time.Millisecond)
	waitUntil(t, "a to run the job", 5*time.Second, func() bool { return len(a.passes()) > 0 })
	b := newServer(t, write, "b")
	b.start("sweep", 20*time.Millisecond)
	a.leases.down.Store(true)
	waitUntil(t, "b to take the job over", 3*testTTL, func() bool { return len(b.passes()) > 0 })
	last, first := a.passes(), b.passes()[0]
	if !last[len(last)-1].Before(first) {
		t.Errorf("a's last pass %v is not before b's first %v", last[len(last)-1], first)
	}
}

// Per-server and per-repo jobs run on every server, with no lease.
func TestLocalScopesRunOnEveryServer(t *testing.T) {
	write := dbtest.Open(t)
	var ran [2]atomic.Int32
	for i, holder := range []string{"a", "b"} {
		s := newServer(t, write, holder)
		s.runner.Start(s.ctx, Job{Name: "health", Scope: PerServer, Interval: 0, Run: func(context.Context) { ran[i].Add(1) }})
	}
	waitUntil(t, "both servers to run it", 5*time.Second, func() bool { return ran[0].Load() == 1 && ran[1].Load() == 1 })
}

// A one-shot cluster job runs on one server at a time: the other waits for
// the lease the first gives up when its pass ends, then runs its own.
func TestAOneShotClusterJobRunsOnOneServerAtATime(t *testing.T) {
	write := dbtest.Open(t)
	var running, overlap, done atomic.Int32
	for _, holder := range []string{"a", "b"} {
		s := newServer(t, write, holder)
		s.runner.Start(s.ctx, Job{Name: "backfill", Scope: Cluster, Run: func(context.Context) {
			if running.Add(1) > 1 {
				overlap.Add(1)
			}
			time.Sleep(testTTL) // longer than a renewal: the lease must be kept
			running.Add(-1)
			done.Add(1)
		}})
	}
	waitUntil(t, "both passes", 10*time.Second, func() bool { return done.Load() == 2 })
	if overlap.Load() != 0 {
		t.Error("the one-shot job ran on both servers at once")
	}
}

// A server that takes a job over runs the pass it missed for want of the
// lease (its Immediate pass at boot here) at once, not an Interval later.
func TestATakeOverRunsTheMissedPass(t *testing.T) {
	write := dbtest.Open(t)
	a := newServer(t, write, "a")
	a.start("daily", time.Hour)
	waitUntil(t, "a's boot pass", 5*time.Second, func() bool { return len(a.passes()) == 1 })
	b := newServer(t, write, "b")
	b.start("daily", time.Hour)
	time.Sleep(5 * testEvery)
	if n := len(b.passes()); n != 0 {
		t.Fatalf("b ran the job %d times while a held it", n)
	}
	a.stop()
	waitUntil(t, "b to run the pass it missed", testTTL/2, func() bool { return len(b.passes()) == 1 })
}

// A wake that reaches a server not holding the job is not lost: the pass
// runs once that server takes the lease.
func TestAWakeOnTheOtherServerRunsOnTakeOver(t *testing.T) {
	write := dbtest.Open(t)
	a := newServer(t, write, "a")
	a.start("index", time.Hour)
	waitUntil(t, "a's boot pass", 5*time.Second, func() bool { return len(a.passes()) == 1 })
	b := newServer(t, write, "b")
	wake := make(chan struct{}, 1)
	var ran atomic.Int32
	b.runner.Start(b.ctx, Job{Name: "index", Scope: Cluster, Interval: time.Hour, Wake: wake,
		Run: func(context.Context) { ran.Add(1) }})
	time.Sleep(2 * testEvery)
	wake <- struct{}{}
	time.Sleep(2 * testEvery)
	if ran.Load() != 0 {
		t.Fatal("b ran a woken pass while a held the job")
	}
	a.stop()
	waitUntil(t, "b to run the woken pass", testTTL/2, func() bool { return ran.Load() == 1 })
}

// A renewal that hangs (a silent connection) does not keep a lost lease's
// pass running: its context ends before the lease can expire, and so
// before another server can start one.
func TestAHungRenewalEndsThePass(t *testing.T) {
	write := dbtest.Open(t)
	a := newServer(t, write, "a")
	var renewed atomic.Int64
	ended := make(chan time.Time, 1)
	started := make(chan struct{}, 1)
	a.runner.Start(a.ctx, Job{Name: "long", Scope: Cluster, Interval: time.Hour, Immediate: true, Run: func(ctx context.Context) {
		started <- struct{}{}
		<-ctx.Done()
		ended <- time.Now()
	}})
	<-started
	b := newServer(t, write, "b")
	var bStarted atomic.Int64
	b.runner.Start(b.ctx, Job{Name: "long", Scope: Cluster, Interval: 20 * time.Millisecond, Run: func(context.Context) {
		bStarted.CompareAndSwap(0, time.Now().UnixNano())
	}})
	renewed.Store(time.Now().UnixNano())
	a.leases.hang.Store(true)
	select {
	case end := <-ended:
		if limit := time.Unix(0, renewed.Load()).Add(testTTL); !end.Before(limit) {
			t.Errorf("a's pass ended at %v, past its lease's expiry %v", end, limit)
		}
		waitUntil(t, "b to take the job over", 3*testTTL, func() bool { return bStarted.Load() != 0 })
		if first := time.Unix(0, bStarted.Load()); !end.Before(first) {
			t.Errorf("b's pass began at %v, before a's ended at %v", first, end)
		}
	case <-time.After(3 * testTTL):
		t.Fatal("a's pass ran on while its renewals hung")
	}
}
