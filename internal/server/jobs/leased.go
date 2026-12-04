package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Leases keep the cluster jobs' leases: a job's lease names the one holder
// that may run it, until the lease expires.
type Leases interface {
	// Take takes name's lease for holder for ttl, or renews it when holder
	// has it, and reports whether holder has it now. A lease another
	// holder has and has not let expire is not taken.
	Take(ctx context.Context, name, holder string, ttl time.Duration) (bool, error)
	// Release gives up name's lease if holder has it.
	Release(ctx context.Context, name, holder string) error
}

// DBLeases keeps the leases in the app database's job_leases table
// (migration 00011_job_leases.sql), on the database's clock.
func DBLeases(write *sql.DB) Leases { return dbLeases{db.New(write)} }

type dbLeases struct{ q *db.Queries }

func (l dbLeases) Take(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	_, err := l.q.TakeJobLease(ctx, db.TakeJobLeaseParams{Name: name, Holder: holder, TtlMs: ttl.Milliseconds()})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (l dbLeases) Release(ctx context.Context, name, holder string) error {
	return l.q.ReleaseJobLease(ctx, db.ReleaseJobLeaseParams{Name: name, Holder: holder})
}

// ProcessHolder names this process as a lease holder: the host and a random
// id of this process, so no two live processes share one, and a restarted
// process waits out its predecessor's leases (at most LeaseTTL).
func ProcessHolder() string {
	host, _ := os.Hostname()
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%s-%d-%s", host, os.Getpid(), hex.EncodeToString(b[:]))
}

// LeaseTTL is how long a cluster job's lease lasts unless renewed. A holder
// renews its leases every LeaseTTL/3, so one that dies or loses the
// database loses its jobs within LeaseTTL, and another server takes them
// at its next try, at most LeaseTTL/3 later.
const LeaseTTL = 30 * time.Second

// Leased runs PerServer and PerRepo jobs as Local does, and a Cluster job
// only on the process holding the job's lease: so with more than one
// server (a deploy runs the old and the new one together), each cluster
// job runs on one of them. The holder keeps renewing its lease, so a job
// stays where it runs, and gives it up when its Start context ends (a
// shutdown), so another server takes it at once. A pass runs only while
// the lease is held and its context is canceled when the lease is lost or
// goes LeaseTTL*2/3 without a renewal, a third of the TTL before another
// server could take it, so passes on two servers overlap only by what a
// pass does after its context ends.
//
// A pass skipped for want of the lease (an Immediate pass at boot, a tick,
// a Wake) is run as soon as this process takes the lease, so a server
// that takes a job over runs it then rather than an Interval later.
//
// A one-shot cluster job (no Interval) waits for its lease, runs once and
// gives the lease up: it runs on one server at a time, on each in turn.
type Leased struct {
	local  *Local
	leases Leases
	holder string
	// ttl and every are LeaseTTL and LeaseTTL/3; tests shrink them.
	ttl, every time.Duration
}

var _ Runner = (*Leased)(nil)

// NewLeased returns a runner that starts every job on local, a cluster job
// under its lease in leases as holder (ProcessHolder). It waits for what
// local waits for (WaitFor) before it takes a lease.
func NewLeased(local *Local, leases Leases, holder string) *Leased {
	return &Leased{local: local, leases: leases, holder: holder, ttl: LeaseTTL, every: LeaseTTL / 3}
}

// Start starts j: on local, and for a cluster job, under its lease.
func (l *Leased) Start(ctx context.Context, j Job) {
	if j.Scope != Cluster {
		l.local.Start(ctx, j)
		return
	}
	ls := &lease{name: j.Name, holder: l.holder, leases: l.leases, ttl: l.ttl, every: l.every}
	run := j.Run
	if j.Interval == 0 {
		j.Run = func(ctx context.Context) { ls.once(ctx, run) }
	} else {
		j.Run = func(ctx context.Context) { ls.pass(ctx, run) }
		// The job's Wake, and the lease's own: a pass missed for want of
		// the lease, run once it is taken.
		ls.kick = make(chan struct{}, 1)
		if wake := j.Wake; wake != nil {
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case <-wake:
						ls.wake()
					}
				}
			}()
		}
		j.Wake = ls.kick
	}
	l.local.Start(ctx, j) // validates j, so a bad job panics before a keeper starts
	if j.Interval > 0 {
		go func() {
			if l.local.ready != nil {
				select {
				case <-l.local.ready:
				case <-ctx.Done():
					return
				}
			}
			ls.keep(ctx)
		}()
	}
}

// lease is one cluster job's lease, as this process knows it.
type lease struct {
	name, holder string
	leases       Leases
	ttl, every   time.Duration

	mu   sync.Mutex
	held bool
	// until is when this process stops counting on the lease without a
	// renewal: a renewal's start plus ttl, less every, a margin for the
	// round trip and the clocks.
	until time.Time
	// tenure lasts while the lease is held: a pass runs under it.
	tenure context.Context
	end    context.CancelFunc
	// tried is when a pass last took the lease itself (pass).
	tried time.Time
	// expiry ends the tenure at until, whatever the keeper is doing (a
	// renewal that hangs on a silent database).
	expiry *time.Timer
	// missed is a pass skipped for want of the lease, and kick the job's
	// Wake that runs it once the lease is taken (interval jobs only).
	missed bool
	kick   chan struct{}
}

// wake runs the job's next pass now, unless one is already asked for.
func (ls *lease) wake() {
	select {
	case ls.kick <- struct{}{}:
	default:
	}
}

// take takes or renews the lease and returns the tenure while it is held,
// nil when it is not.
func (ls *lease) take(ctx context.Context) context.Context {
	sent := time.Now()
	// A renewal that outlasts every could not keep the lease anyway.
	tctx, cancel := context.WithTimeout(ctx, ls.every)
	ok, err := ls.leases.Take(tctx, ls.name, ls.holder, ls.ttl)
	cancel()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	switch {
	case err != nil:
		// The database did not answer: the lease is still ours until
		// until, and another server cannot take it before it expires.
		if ctx.Err() == nil {
			log.WarnContext(ctx, "jobs: renew a cluster job's lease", "job", ls.name, "err", err)
		}
		if ls.held && time.Now().After(ls.until) {
			ls.lose()
		}
	case ok:
		if !ls.held {
			ls.held = true
			ls.tenure, ls.end = context.WithCancel(context.WithoutCancel(ctx))
			if ls.missed && ls.kick != nil {
				ls.missed = false
				ls.wake()
			}
		}
		ls.until = sent.Add(ls.ttl - ls.every)
		if ls.expiry == nil {
			ls.expiry = time.AfterFunc(time.Until(ls.until), ls.expire)
		} else {
			ls.expiry.Reset(time.Until(ls.until))
		}
	default:
		ls.lose()
	}
	if ls.held {
		return ls.tenure
	}
	return nil
}

// expire ends the tenure once until has passed with no renewal.
func (ls *lease) expire() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.held && !time.Now().Before(ls.until) {
		ls.lose()
	}
}

// current is the tenure while the lease is held and not past until. The
// caller holds ls.mu.
func (ls *lease) current() context.Context {
	if !ls.held {
		return nil
	}
	if time.Now().After(ls.until) {
		ls.lose()
		return nil
	}
	return ls.tenure
}

// lose ends the tenure. The caller holds ls.mu.
func (ls *lease) lose() {
	if ls.held {
		ls.held = false
		ls.end()
		if ls.expiry != nil {
			ls.expiry.Stop()
		}
	}
}

// keep takes the lease and renews it every ls.every until ctx ends, then
// gives it up, so another server takes the job at once rather than after
// the TTL.
func (ls *lease) keep(ctx context.Context) {
	for {
		ls.take(ctx)
		select {
		case <-ctx.Done():
			ls.release(ctx)
			return
		case <-time.After(ls.every):
		}
	}
}

// release gives up the lease, here and in the store.
func (ls *lease) release(ctx context.Context) {
	ls.mu.Lock()
	ls.lose()
	ls.mu.Unlock()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ls.every)
	defer cancel()
	if err := ls.leases.Release(rctx, ls.name, ls.holder); err != nil {
		log.WarnContext(rctx, "jobs: give up a cluster job's lease; it expires on its own", "job", ls.name, "err", err)
	}
}

// pass runs one pass of an interval job if this process holds its lease,
// under a context canceled if the lease is lost. A process that does not
// hold it tries to take it itself at most once every ls.every (the keeper
// may not have tried yet, as for an Immediate pass at boot), and else
// skips the pass.
func (ls *lease) pass(ctx context.Context, run func(context.Context)) {
	ls.mu.Lock()
	tenure := ls.current()
	tryNow := tenure == nil && time.Since(ls.tried) >= ls.every
	if tryNow {
		ls.tried = time.Now()
		ls.missed = false // this pass is the one missed; a failed take sets it again
	}
	ls.mu.Unlock()
	if tryNow {
		tenure = ls.take(ctx)
	}
	if tenure == nil {
		ls.mu.Lock()
		ls.missed = true
		ls.mu.Unlock()
		return
	}
	under(ctx, tenure, run)
}

// once runs a one-shot job: it waits for the lease, renews it while the
// pass runs, and gives it up after.
func (ls *lease) once(ctx context.Context, run func(context.Context)) {
	var tenure context.Context
	for {
		if tenure = ls.take(ctx); tenure != nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(ls.every):
		}
	}
	kctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-kctx.Done():
				return
			case <-time.After(ls.every):
				ls.take(kctx)
			}
		}
	}()
	under(ctx, tenure, run)
	stop()
	<-done
	ls.release(ctx)
}

// under runs run with a context that ctx's end or tenure's ends.
func under(ctx, tenure context.Context, run func(context.Context)) {
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(tenure, cancel)
	defer stop()
	run(pctx)
}
