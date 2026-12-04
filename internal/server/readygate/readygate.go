// Package readygate holds the server's requests and background jobs until
// the app database is ready (docs/design/2026-10-30-app-tables-to-postgres.md,
// When Postgres is down).
//
// The server always starts, whatever its database is doing: on a volume
// service a crash loop is what turns a leftover setting into an outage
// (the 2026-10-19 outage). So the
// database's setup and the boot work that reads it run here, as steps,
// retried with a backoff until each succeeds. Until the last one has, the
// gate is closed: every request but the health check gets a 503 and no
// background job runs. The health check reports which step the gate waits
// on and since when, and a gate closed for more than five minutes logs an
// error each minute, which reaches PostHog without the database.
//
// The steps finish quickly when Postgres answers; a database that does not
// answer keeps the gate closed until it does.
package readygate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

const (
	// firstBackoff and maxBackoff bound the wait between attempts at a
	// failing step.
	firstBackoff = time.Second
	maxBackoff   = 30 * time.Second
	// waitingPoll is the wait between attempts at a step that waits on an
	// operator (Waiting), such as the app tables' import: the gate opens
	// within it of the operator's move. waitingLogEvery spaces the log
	// lines of such a wait.
	waitingPoll     = time.Second
	waitingLogEvery = 30 * time.Second
	// alertAfter is how long the gate stays closed before it logs an
	// error, and alertEvery how often it logs one after that.
	alertAfter = 5 * time.Minute
	alertEvery = time.Minute
	// healthPath and readyPath answer while the gate is closed.
	healthPath = "/api/v1/health"
	readyPath  = "/api/v1/ready"
	// warmCap bounds how long an open gate waits for its warm-ups before
	// it reports the server ready anyway. It stays under Railway's
	// health check timeout (300 s on gitstack.sh), so a slow warm-up makes
	// a slow deploy rather than a failed one.
	warmCap = 4 * time.Minute
	// retryAfter is the Retry-After a held request gets, in seconds.
	retryAfter = "30"
)

// waitingError marks a step's error as a wait on an operator (Waiting).
type waitingError struct{ err error }

func (e waitingError) Error() string { return e.err.Error() }
func (e waitingError) Unwrap() error { return e.err }

// Waiting marks err, a step's error, as the step waiting on something an
// operator does rather than failing: the gate then tries it again every
// second, not with a backoff, so it opens moments after the operator's
// move (the app tables' import), and logs the wait at most every 30
// seconds.
func Waiting(err error) error {
	if err == nil {
		return nil
	}
	return waitingError{err}
}

// Gate is closed until its steps have all run once without an error.
type Gate struct {
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) bool

	mu      sync.Mutex
	prepare []step
	boot    []step
	ready   bool
	waiting string // the step the gate waits on, "" once open
	lastErr error
	since   time.Time // closed since (boot), or open since
	done    chan struct{}

	failed   chan struct{}
	failOnce sync.Once

	warming   []string // the warm-ups not yet done
	warm      chan struct{}
	warmOnce  sync.Once
	warmTimer func(time.Duration) <-chan time.Time
}

type step struct {
	name string
	run  func(context.Context) error
}

// Status is the gate's state as the health check reports it.
type Status struct {
	Ready bool
	// WaitingOn names the step the gate waits on; "" when it is open.
	WaitingOn string
	// Err is the step's last error, nil when it has not failed. It stays
	// in the server's own log: the health check is public and an error
	// can carry paths or repo names.
	Err error
	// Since is when the gate closed (the boot) or, once open, opened.
	Since time.Time
	// Warm is true once the gate is open and its warm-ups are done (or
	// warmCap has passed): the server is ready for traffic.
	Warm bool
	// Warming names a warm-up still running on an open gate, "" when
	// none is.
	Warming string
}

// New returns a closed gate with no steps.
func New() *Gate {
	g := &Gate{now: time.Now, sleep: sleepCtx, done: make(chan struct{}), failed: make(chan struct{}),
		warm: make(chan struct{}), warmTimer: time.After}
	g.since = g.now()
	g.waiting = "start"
	return g
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Prepare adds a step that readies the database itself: its connection and
// migrations, then the checks that must pass before anything reads it.
// Prepare steps run first, in the order added.
func (g *Gate) Prepare(name string, run func(context.Context) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prepare = append(g.prepare, step{name, run})
}

// Boot adds boot work that reads the database: it runs after every Prepare
// step, in the order added, and before the gate opens. A step must be safe
// to run again after it failed.
func (g *Gate) Boot(name string, run func(context.Context) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boot = append(g.boot, step{name, run})
}

// WarmUp adds work that runs once the gate is open and that the server
// should finish before it takes traffic, such as filling the repo caches a
// new server starts without. Requests are served meanwhile (the gate is
// open), but the ready check (/api/v1/ready) answers 503 until every
// warm-up has called its done, or warmCap has passed, so during a deploy
// the platform keeps sending traffic to the old server. done may be called
// more than once; the first call counts. Add warm-ups before Run.
func (g *Gate) WarmUp(name string) (done func()) {
	g.mu.Lock()
	g.warming = append(g.warming, name)
	g.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { g.warmUpDone(name) }) }
}

func (g *Gate) warmUpDone(name string) {
	g.mu.Lock()
	if i := slices.Index(g.warming, name); i >= 0 {
		g.warming = slices.Delete(g.warming, i, i+1)
	}
	finished := len(g.warming) == 0 && g.ready
	since := g.since
	g.mu.Unlock()
	if finished {
		g.markWarm("warm-up done", "took", g.now().Sub(since).String())
	}
}

func (g *Gate) markWarm(msg string, args ...any) {
	g.warmOnce.Do(func() {
		close(g.warm)
		log.Info(msg, args...)
	})
}

// capWarm reports the server ready warmCap after the gate opened if its
// warm-ups have not finished by then.
func (g *Gate) capWarm(ctx context.Context) {
	select {
	case <-g.warm:
	case <-ctx.Done():
	case <-g.warmTimer(warmCap):
		g.mu.Lock()
		left := slices.Clone(g.warming)
		g.mu.Unlock()
		g.markWarm("warm-up still running after its cap; reporting ready", "cap", warmCap.String(), "warming", left)
	}
}

// Warm is closed once the gate is open and its warm-ups are done, or
// warmCap after it opened.
func (g *Gate) Warm() <-chan struct{} { return g.warm }

func (g *Gate) isWarm() bool {
	select {
	case <-g.warm:
		return true
	default:
		return false
	}
}

// Done is closed when the gate opens.
func (g *Gate) Done() <-chan struct{} { return g.done }

// Failed is closed the first time a step fails: the boot is no longer
// just slow, so the server should listen and answer 503 while it retries.
func (g *Gate) Failed() <-chan struct{} { return g.failed }

// Ready reports whether the gate is open.
func (g *Gate) Ready() bool {
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

// Status is the gate's state now.
func (g *Gate) Status() Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := Status{Ready: g.ready, WaitingOn: g.waiting, Err: g.lastErr, Since: g.since, Warm: g.isWarm()}
	if g.ready && !st.Warm && len(g.warming) > 0 {
		st.Warming = g.warming[0]
	}
	return st
}

// Run runs the steps added so far, each until it succeeds, then opens the
// gate. It returns when the gate opens or ctx is done. Steps added after
// Run starts are not run. Run once; a second Run on an open gate returns.
func (g *Gate) Run(ctx context.Context) {
	if g.Ready() {
		return
	}
	g.mu.Lock()
	steps := append(append([]step(nil), g.prepare...), g.boot...)
	g.mu.Unlock()

	alertCtx, stopAlerts := context.WithCancel(ctx)
	defer stopAlerts()
	go g.alert(alertCtx)

	start := g.now()
	for _, s := range steps {
		backoff := firstBackoff
		g.setWaiting(s.name, nil)
		var logged time.Time
		var loggedErr string
		for {
			began := g.now()
			err := s.run(ctx)
			if err == nil {
				if took := g.now().Sub(began); took >= time.Second {
					log.InfoContext(ctx, "app database boot step done", "step", s.name, "took", took.String())
				}
				break
			}
			if ctx.Err() != nil {
				return
			}
			g.setWaiting(s.name, err)
			g.failOnce.Do(func() { close(g.failed) })
			var waiting waitingError
			if errors.As(err, &waiting) {
				if err.Error() != loggedErr || g.now().Sub(logged) >= waitingLogEvery {
					log.WarnContext(ctx, "app database not ready; waiting", "step", s.name, "err", err, "retry_in", waitingPoll.String())
					logged, loggedErr = g.now(), err.Error()
				}
				if !g.sleep(ctx, waitingPoll) {
					return
				}
				continue
			}
			log.WarnContext(ctx, "app database not ready; retrying", "step", s.name, "err", err, "retry_in", backoff.String())
			if !g.sleep(ctx, backoff) {
				return
			}
			backoff = min(2*backoff, maxBackoff)
		}
	}
	g.mu.Lock()
	g.ready, g.waiting, g.lastErr, g.since = true, "", nil, g.now()
	warming := len(g.warming)
	g.mu.Unlock()
	close(g.done)
	log.InfoContext(ctx, "app database ready", "took", g.now().Sub(start).String(), "steps", len(steps))
	if warming == 0 {
		g.markWarm("no warm-up to wait for; ready for traffic")
		return
	}
	go g.capWarm(ctx)
}

func (g *Gate) setWaiting(name string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.waiting, g.lastErr = name, err
}

// alert logs an error each minute once the gate has been closed for
// alertAfter. It is the closed gate's alarm that needs no database: the
// error log reaches PostHog as an exception (analytics/slog.go), where an
// alert on its message pages the operator. It is the gate's own loop
// rather than a jobs.Runner job because the runner's jobs wait for this
// gate.
func (g *Gate) alert(ctx context.Context) {
	for g.sleep(ctx, alertEvery) {
		st := g.Status()
		if st.Ready {
			return
		}
		closed := g.now().Sub(st.Since)
		if closed < alertAfter {
			continue
		}
		args := []any{"step", st.WaitingOn, "closed_since", st.Since.UTC().Format(time.RFC3339), "closed_minutes", int(closed.Minutes())}
		if st.Err != nil {
			args = append(args, "err", st.Err)
		}
		log.ErrorContext(ctx, "app database not ready: the server answers 503 to every request", args...)
	}
}

// Wrap holds every request but the health and ready checks while the gate
// is closed, answering 503 with a Retry-After, as maintenance mode does.
func (g *Gate) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.Ready() || r.URL.Path == healthPath || r.URL.Path == readyPath {
			next.ServeHTTP(w, r)
			return
		}
		// The router's middleware never sees a held request, so the gate
		// names the build itself, as every API response does.
		w.Header().Set(protocol.HeaderServer, buildinfo.Version)
		w.Header().Set("Retry-After", retryAfter)
		const msg = "The database is unavailable. Try again shortly."
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "database_unavailable", "message": msg}})
			return
		}
		http.Error(w, msg, http.StatusServiceUnavailable)
	})
}
