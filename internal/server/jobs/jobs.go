// Package jobs runs the server's background jobs (#312,
// docs/design/2026-09-30-scale-out.md). Every periodic loop goes through a
// Runner rather than its own ticker, and every job declares its Scope, so
// that once there is more than one server each job runs in the right place:
// a cluster job on one holder, a per-repo job next to the repos, a
// per-server job on every server.
//
// Local runs every job in this process. The server runs Leased over it,
// which runs a Cluster job only on the process holding the job's lease in
// the app database (docs/design/2026-11-15-no-volume.md: a deploy runs two
// servers at once).
package jobs

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Scope says where a job runs once there is more than one server.
type Scope int

const (
	// Cluster jobs run on one holder for the whole deployment: sweeps over
	// shared state, such as billing reconciles or the GitHub backstop poll.
	// Under Leased the holder is the process holding the job's lease.
	Cluster Scope = iota + 1
	// PerRepo jobs run on the git side, where the repos they touch live:
	// once per git server, over the repos it holds.
	PerRepo
	// PerServer jobs run on every server process, over state that process
	// holds: its health snapshot, its caches, its in-memory stores.
	PerServer
)

// Job is one background job.
type Job struct {
	// Name identifies the job; it is unique within a Runner.
	Name string
	// Scope is where the job runs. It must be set.
	Scope Scope
	// Interval is the time between runs. Zero runs the job once, at start.
	Interval time.Duration
	// Immediate runs the job once at start, before the first interval.
	Immediate bool
	// First, when set, is the wait before the first run in place of
	// Interval: a job whose interval outlasts most processes (frequent
	// deploys) still runs in each one. Later runs come every Interval
	// after the first. It cannot be set with Immediate.
	First time.Duration
	// Wake, when set, runs the job early each time it receives. It is
	// in-process only: under a runner that leases Cluster jobs, a wake
	// reaches the job only on the server holding the lease, so Interval is
	// the cross-server backstop.
	Wake <-chan struct{}
	// Run does one pass. Runs of a job never overlap, and none starts once
	// the Start context is done. A pass that panics is logged and the job
	// keeps its schedule.
	Run func(ctx context.Context)
}

// Runner starts background jobs. A job runs until the context given to
// Start is done.
type Runner interface {
	Start(ctx context.Context, j Job)
}

// Local runs every job in this process, each on its own goroutine.
type Local struct {
	// newTicker is time.NewTicker and newTimer time.NewTimer, swapped by
	// tests for a manual clock.
	newTicker func(time.Duration) (<-chan time.Time, func())
	newTimer  func(time.Duration) (<-chan time.Time, func())

	// ready, when set, holds every job's first run until it is closed
	// (WaitFor).
	ready <-chan struct{}

	// now is time.Now, for the liveness reading's ages.
	now func() time.Time
	// passes records each job's running pass, for Liveness.
	passes passes

	mu    sync.Mutex
	names map[string]bool
}

var _ Runner = (*Local)(nil)

// NewLocal returns a runner that runs every job in this process.
func NewLocal() *Local {
	return &Local{newTicker: realTicker, newTimer: realTimer, now: time.Now, names: map[string]bool{}}
}

// WaitFor makes every job wait for ready to close before its first run,
// its Immediate one included: the server's ready gate, so that no job
// reads the app database before it is migrated and the boot work has run.
// It returns l.
func (l *Local) WaitFor(ready <-chan struct{}) *Local {
	l.ready = ready
	return l
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

func realTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// Start validates j and runs it on a new goroutine. An invalid job or a
// reused name is a wiring bug, so it panics at boot rather than leaving a
// job silently unscheduled.
func (l *Local) Start(ctx context.Context, j Job) {
	if err := j.validate(); err != nil {
		panic(err)
	}
	l.mu.Lock()
	dup := l.names[j.Name]
	l.names[j.Name] = true
	l.mu.Unlock()
	if dup {
		panic(fmt.Sprintf("jobs: job %q started twice", j.Name))
	}
	l.passes.add(j)
	go l.run(ctx, j)
}

func (l *Local) run(ctx context.Context, j Job) {
	if l.ready != nil {
		select {
		case <-l.ready:
		case <-ctx.Done():
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	if j.Interval == 0 {
		l.pass(ctx, j)
		return
	}
	if j.Immediate {
		l.pass(ctx, j)
	}
	if j.First > 0 {
		first, stopFirst := l.newTimer(j.First)
		select {
		case <-ctx.Done():
			stopFirst()
			return
		case <-first:
		case <-j.Wake:
		}
		stopFirst()
		if ctx.Err() != nil {
			return
		}
		l.pass(ctx, j)
	}
	tick, stop := l.newTicker(j.Interval)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		case <-j.Wake:
		}
		if ctx.Err() != nil {
			return
		}
		l.pass(ctx, j)
	}
}

// pass runs one pass of j, noting it in l's liveness record while it
// runs.
func (l *Local) pass(ctx context.Context, j Job) {
	end := l.passes.begin(j.Name, l.now())
	end(runOnce(ctx, j))
}

// runOnce runs one pass of j. A pass that panics is logged as an error,
// with the job's name and the stack, and the job keeps its schedule: a
// background job's panic must not take the process down with it.
// panicked reports one.
func runOnce(ctx context.Context, j Job) (panicked bool) {
	ctx = context.WithValue(ctx, jobKey{}, j.Name)
	defer func() {
		if p := recover(); p != nil {
			panicked = true
			errcount.Add(errcount.Panic)
			log.ErrorContext(ctx, "job panicked", "job", j.Name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		}
	}()
	j.Run(ctx)
	return false
}

// Traced returns j with each pass under a root span of its own,
// "job.<name>" (tracing.Root), carrying the pass's bucket, Postgres and
// git totals, so background work that no request waits on still shows in
// the traces. Wrap the job before starting it: under Leased, a pass this
// process skips for want of the lease then adds no span.
func Traced(j Job) Job {
	run, name := j.Run, "job."+j.Name
	j.Run = func(ctx context.Context) {
		ctx, end := tracing.Root(ctx, name)
		defer end()
		run(ctx)
	}
	return j
}

// jobKey marks the context of a job's pass with the job's name.
type jobKey struct{}

// InJob reports whether ctx is, or descends from, the context of a
// background job's pass, and which job's: work a job started rather than
// a request.
func InJob(ctx context.Context) (string, bool) {
	name, ok := ctx.Value(jobKey{}).(string)
	return name, ok
}

func (j Job) validate() error {
	switch {
	case j.Name == "":
		return fmt.Errorf("jobs: job has no name")
	case j.Scope < Cluster || j.Scope > PerServer:
		return fmt.Errorf("jobs: job %q declares no scope", j.Name)
	case j.Run == nil:
		return fmt.Errorf("jobs: job %q has no Run", j.Name)
	case j.Interval < 0:
		return fmt.Errorf("jobs: job %q has a negative interval", j.Name)
	case j.Interval == 0 && j.Wake != nil:
		return fmt.Errorf("jobs: one-shot job %q cannot take a Wake channel", j.Name)
	case j.First < 0:
		return fmt.Errorf("jobs: job %q has a negative first wait", j.Name)
	case j.First > 0 && (j.Interval == 0 || j.Immediate):
		return fmt.Errorf("jobs: job %q sets First with Immediate or without an interval", j.Name)
	}
	return nil
}
