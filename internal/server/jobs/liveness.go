package jobs

import (
	"slices"
	"sync"
	"time"
)

// StuckAfter is how long a pass of a job with an interval may run before
// the job counts as stuck: twice its interval, and at least
// minStuckAfter. Passes never overlap, so a pass that never returns stops
// its job for good; the liveness reading (Liveness) is what shows it. A
// one-shot job (no interval) is never stuck: it may wait as long as it
// needs, such as a cluster job waiting for its lease.
func StuckAfter(j Job) time.Duration {
	if j.Interval <= 0 {
		return 0
	}
	return max(2*j.Interval, minStuckAfter)
}

// minStuckAfter is the least StuckAfter: a job that runs every minute
// may still take a while once (a catch-up over many repos after a
// deploy).
const minStuckAfter = 15 * time.Minute

// Liveness is one reading of a runner's jobs in this process, for
// server_health: the passes running now, the oldest of them, the jobs
// stuck in a pass past StuckAfter, and the passes that panicked since the
// process started.
type Liveness struct {
	// Jobs is how many jobs were started; Running how many passes run now.
	Jobs    int
	Running int
	// Longest is how long the oldest running pass has run; 0 with none.
	Longest time.Duration
	// Stuck names the jobs whose running pass is past StuckAfter, sorted.
	Stuck []string
	// PanicsTotal counts the passes that panicked. Cumulative.
	PanicsTotal uint64
}

// Reporter is a Runner that reads its jobs' liveness: Local and Leased.
type Reporter interface {
	Liveness() Liveness
}

var (
	_ Reporter = (*Local)(nil)
	_ Reporter = (*Leased)(nil)
)

// passes is a runner's record of its jobs' passes.
type passes struct {
	mu     sync.Mutex
	jobs   map[string]*passState
	panics uint64
}

// passState is one job's: when its running pass started (zero when none
// runs) and how long it may run.
type passState struct {
	running time.Time
	limit   time.Duration
}

func (p *passes) add(j Job) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jobs == nil {
		p.jobs = map[string]*passState{}
	}
	p.jobs[j.Name] = &passState{limit: StuckAfter(j)}
}

// begin notes a pass of name starting at now; the func it returns notes
// its end, and whether it panicked.
func (p *passes) begin(name string, now time.Time) func(panicked bool) {
	p.mu.Lock()
	st := p.jobs[name]
	if st != nil {
		st.running = now
	}
	p.mu.Unlock()
	return func(panicked bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if st != nil {
			st.running = time.Time{}
		}
		if panicked {
			p.panics++
		}
	}
}

func (p *passes) liveness(now time.Time) Liveness {
	p.mu.Lock()
	defer p.mu.Unlock()
	lv := Liveness{Jobs: len(p.jobs), PanicsTotal: p.panics}
	for name, st := range p.jobs {
		if st.running.IsZero() {
			continue
		}
		lv.Running++
		age := now.Sub(st.running)
		lv.Longest = max(lv.Longest, age)
		if st.limit > 0 && age > st.limit {
			lv.Stuck = append(lv.Stuck, name)
		}
	}
	slices.Sort(lv.Stuck)
	return lv
}

// Liveness reads l's jobs.
func (l *Local) Liveness() Liveness { return l.passes.liveness(l.now()) }

// Liveness reads l's jobs: its local runner's, which runs every pass,
// a cluster job's under its lease included.
func (l *Leased) Liveness() Liveness { return l.local.Liveness() }
