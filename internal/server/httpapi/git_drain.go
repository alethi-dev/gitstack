package httpapi

import (
	"context"
	"sync"
	"time"
)

// Shutdown and in-flight git subprocesses.
//
// A deploy on a volume-backed service is a hard restart: the platform sends
// SIGTERM, waits a bounded drain window, then SIGKILLs. Before issue #263 the
// server answered SIGTERM with a five-second http.Server.Shutdown, after
// which it force-closed every connection, cancelling the request contexts
// that receive-pack and upload-pack subprocesses run under. A push caught in
// that window was killed wherever it happened to be, and one killed between
// the pre-receive hook and the ref commit poisoned the repository for every
// client.
//
// The server now drains instead. On SIGTERM it flips draining, so the git
// admission gate (acquireGitSlot, which both info/refs and the RPC handler
// pass through) refuses NEW git requests with the existing 503 plus
// Retry-After (gs already backs off on that status, and the git CLI never
// starts a transfer it cannot finish). It then waits for every in-flight git
// subprocess to exit, bounded by the grace the caller passes, and only after
// that does the ordinary HTTP shutdown run. A push that is still running
// when the grace expires is logged by name so the next incident can be read
// from the log.

// gitProc describes one running git subprocess for the drain report.
type gitProc struct {
	Service   string // git-receive-pack or git-upload-pack
	Repo      string // <ns>/<name>
	Principal string // gitPrincipal(r)
	Started   time.Time
}

// gitInflight counts the git subprocesses currently running and lets a
// drainer wait for the count to reach zero.
type gitInflight struct {
	mu    sync.Mutex
	seq   uint64
	procs map[uint64]gitProc
	// idle is closed when procs empties; nil while it is already empty.
	idle chan struct{}
}

func newGitInflight() *gitInflight {
	return &gitInflight{procs: map[uint64]gitProc{}}
}

// add registers a running subprocess and returns the func that unregisters
// it. Callers defer it around cmd.Run.
func (g *gitInflight) add(p gitProc) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.procs) == 0 {
		g.idle = make(chan struct{})
	}
	g.seq++
	id := g.seq
	g.procs[id] = p
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			delete(g.procs, id)
			if len(g.procs) == 0 && g.idle != nil {
				close(g.idle)
				g.idle = nil
			}
		})
	}
}

// wait blocks until no git subprocess is running or ctx is done. It returns
// the subprocesses still running when it gave up; nil means the server went
// idle in time.
func (g *gitInflight) wait(ctx context.Context) []gitProc {
	for {
		g.mu.Lock()
		if len(g.procs) == 0 {
			g.mu.Unlock()
			return nil
		}
		idle := g.idle
		g.mu.Unlock()
		select {
		case <-idle:
			// Loop: a new process may have started in between (draining
			// refuses new git requests, so in practice this returns).
		case <-ctx.Done():
			return g.snapshot()
		}
	}
}

// snapshot copies the running set for a report.
func (g *gitInflight) snapshot() []gitProc {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]gitProc, 0, len(g.procs))
	for _, p := range g.procs {
		out = append(out, p)
	}
	return out
}

// active is the number of git subprocesses running now.
func (g *gitInflight) active() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.procs)
}

// BeginDrain stops admitting new git requests: from now on acquireGitSlot
// answers 503 with Retry-After. It also ends the event streams at once
// (BeginShutdown), rather than after the git drain: the platform has moved
// traffic to the new server by the time this one is told to stop, so a
// browser that reconnects reaches the new one, where the events are, and
// does not sit on this one for the drain's two minutes. Idempotent.
// Everything else keeps serving until the caller runs the HTTP shutdown.
func (s *Server) BeginDrain() {
	s.draining.Store(true)
	s.BeginShutdown()
}

// Draining reports whether BeginDrain has been called.
func (s *Server) Draining() bool {
	return s.draining.Load()
}

// DrainGit waits for the git subprocesses that were already running when
// BeginDrain was called to finish, until ctx is done. It returns a
// description of every subprocess still running when it gave up, one
// "service repo principal running_for" line per process, so the caller can
// log them before the shutdown kills them. An empty result means every git
// operation completed.
func (s *Server) DrainGit(ctx context.Context) []gitProc {
	return s.gitInflight.wait(ctx)
}
