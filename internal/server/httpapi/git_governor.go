package httpapi

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Git subprocess governance (#135). Every smart-HTTP request spawns a git
// subprocess that can run for up to local.SubprocessTimeout (10 minutes) and
// hold a core plus pack-generation memory for its lifetime. Anonymous
// fetches of public repos reach this path, so without caps a single
// client — or a single hot repo — can occupy the whole box. The limits are
// constants (mirroring githubapp.MaxPending's posture): they bound abuse,
// not legitimate concurrency, so they sit far above normal traffic.
const (
	// defaultGitMaxProcesses caps git subprocesses process-wide. Each
	// upload-pack can saturate a core while packing, so this is roughly
	// "how many cores may git transport consume"; demand beyond it queues.
	defaultGitMaxProcesses = 32
	// defaultGitMaxPerRepo keeps one hot repository from consuming the
	// global pool (e.g. a popular public repo being crawled).
	defaultGitMaxPerRepo = 8
	// defaultGitMaxPerPrincipal keeps one user — or one anonymous IP —
	// from consuming the global pool, while still letting a CI runner or
	// an agent fleet behind one token run parallel fetches.
	defaultGitMaxPerPrincipal = 8
	// defaultGitMaxQueued bounds how many requests may wait for capacity.
	// A queued request holds only a goroutine, but the queue must still
	// be finite or a flood parks unbounded work.
	defaultGitMaxQueued = 64
	// defaultGitQueueWait is how long a queued request waits for capacity
	// before being rejected with 503. Long enough to absorb a burst of
	// CI fetches; short enough that clients get a clear overload signal
	// instead of a hung connection.
	defaultGitQueueWait = 10 * time.Second
)

// gitLimits parameterizes the governor so tests can shrink the caps.
type gitLimits struct {
	MaxProcesses    int
	MaxPerRepo      int
	MaxPerPrincipal int
	MaxQueued       int
	QueueWait       time.Duration
}

func defaultGitLimits() gitLimits {
	return gitLimits{
		MaxProcesses:    defaultGitMaxProcesses,
		MaxPerRepo:      defaultGitMaxPerRepo,
		MaxPerPrincipal: defaultGitMaxPerPrincipal,
		MaxQueued:       defaultGitMaxQueued,
		QueueWait:       defaultGitQueueWait,
	}
}

// errGitOverloaded is returned by acquire when a cap or the queue wait is
// exhausted. The HTTP layer maps it to 503 + Retry-After.
var errGitOverloaded = errors.New("git subprocess limit reached")

// gitGovernor is the bounded admission gate in front of git subprocess
// spawns. A request needs global, per-repo, AND per-principal capacity;
// when any of the three is spent it joins a bounded queue for up to
// QueueWait rather than failing a legitimate burst outright. Wake-ups
// ride a generation channel: every release closes-and-replaces gen, and
// waiters re-check capacity. It also keeps the counters surfaced on the
// admin status endpoint: active processes, queue depth, rejected work,
// and completed request durations.
type gitGovernor struct {
	limits gitLimits

	mu           sync.Mutex
	active       int
	queued       int
	perRepo      map[string]int
	perPrincipal map[string]int
	gen          chan struct{}

	rejected  uint64
	completed uint64
	totalMS   uint64
}

func newGitGovernor(l gitLimits) *gitGovernor {
	return &gitGovernor{
		limits:       l,
		perRepo:      map[string]int{},
		perPrincipal: map[string]int{},
		gen:          make(chan struct{}),
	}
}

// fitsLocked reports whether (repoKey, principalKey) has capacity on all
// three axes. Caller holds mu.
func (g *gitGovernor) fitsLocked(repoKey, principalKey string) bool {
	return g.active < g.limits.MaxProcesses &&
		g.perRepo[repoKey] < g.limits.MaxPerRepo &&
		g.perPrincipal[principalKey] < g.limits.MaxPerPrincipal
}

// acquire reserves a subprocess slot for (repoKey, principalKey). On
// success it returns a release func the caller MUST invoke when the
// subprocess finishes (idempotent). Without capacity it waits — bounded
// by QueueWait, MaxQueued, and ctx — and returns errGitOverloaded when
// the wait is disabled, full, canceled, or expires.
func (g *gitGovernor) acquire(ctx context.Context, repoKey, principalKey string) (func(), error) {
	waiting := false
	var deadline <-chan time.Time
	for {
		g.mu.Lock()
		if g.fitsLocked(repoKey, principalKey) {
			g.active++
			g.perRepo[repoKey]++
			g.perPrincipal[principalKey]++
			if waiting {
				g.queued--
			}
			g.mu.Unlock()
			return g.releaseFunc(repoKey, principalKey), nil
		}
		if !waiting {
			if g.limits.QueueWait <= 0 || g.queued >= g.limits.MaxQueued {
				g.rejected++
				g.mu.Unlock()
				return nil, errGitOverloaded
			}
			g.queued++
			waiting = true
			timer := time.NewTimer(g.limits.QueueWait)
			defer timer.Stop()
			deadline = timer.C
		}
		gen := g.gen
		g.mu.Unlock()

		select {
		case <-gen:
			// Capacity may have freed; loop and re-check.
		case <-deadline:
			g.abandonQueue()
			return nil, errGitOverloaded
		case <-ctx.Done():
			g.abandonQueue()
			return nil, errGitOverloaded
		}
	}
}

// releaseFunc builds the idempotent release closure for one admitted
// request: return the capacity, record the duration, and wake waiters.
func (g *gitGovernor) releaseFunc(repoKey, principalKey string) func() {
	start := time.Now()
	var once sync.Once
	return func() {
		once.Do(func() {
			elapsed := uint64(time.Since(start).Milliseconds())
			g.mu.Lock()
			g.active--
			g.perRepo[repoKey]--
			g.perPrincipal[principalKey]--
			g.dropZeroLocked(repoKey, principalKey)
			g.completed++
			g.totalMS += elapsed
			// Wake every waiter to re-check capacity: close the current
			// generation and start a new one.
			close(g.gen)
			g.gen = make(chan struct{})
			g.mu.Unlock()
		})
	}
}

// abandonQueue removes a timed-out or canceled waiter and counts the
// rejection.
func (g *gitGovernor) abandonQueue() {
	g.mu.Lock()
	g.queued--
	g.rejected++
	g.mu.Unlock()
}

// dropZeroLocked removes exhausted counter keys so the maps stay bounded
// by the number of concurrently active repos/principals. Caller holds mu.
func (g *gitGovernor) dropZeroLocked(repoKey, principalKey string) {
	if g.perRepo[repoKey] <= 0 {
		delete(g.perRepo, repoKey)
	}
	if g.perPrincipal[principalKey] <= 0 {
		delete(g.perPrincipal, principalKey)
	}
}

// gitMetrics is the admin-status snapshot of the governor's counters.
type gitMetrics struct {
	Active          int
	Queued          int
	Rejected        uint64
	Completed       uint64
	TotalDurationMS uint64
}

func (g *gitGovernor) metrics() gitMetrics {
	g.mu.Lock()
	defer g.mu.Unlock()
	return gitMetrics{
		Active:          g.active,
		Queued:          g.queued,
		Rejected:        g.rejected,
		Completed:       g.completed,
		TotalDurationMS: g.totalMS,
	}
}
