package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// Bounded discussion mutations (#168). Review comment POSTs were observed
// hanging server-side for more than 30s under concurrent load, with the
// client stuck on "Sending" and no error ever surfaced.
//
// A discussion mutation is a chain of small steps (the pre-append reads,
// the op append, the aggregate rebuild), none slow alone, each of which
// stretches under load until the sum passes 30s with the request context
// never expiring. The fix: run each discussion mutation under a
// server-side deadline with its response buffered; when the deadline fires
// the client receives an explicit 503 + Retry-After stating whether the op
// was durably appended, and the phase timings are logged so a recurrence
// names the hop that stalled.
const (
	// defaultReviewMutationTimeout bounds one discussion mutation end to
	// end. The healthy path is tens of milliseconds; 15s is far above any
	// legitimate mutation but well under the >30s silent hangs #168
	// documents (and under typical proxy write timeouts).
	defaultReviewMutationTimeout = 15 * time.Second
	// slowMutationLogThreshold is the elapsed time past which a mutation
	// that still completed logs its phase timings. The instrumentation
	// half of #168: stalls short of the deadline stay visible.
	slowMutationLogThreshold = 2 * time.Second
)

// mutationClock tracks the phase transitions of one bounded mutation so a
// timeout or slow completion can report where the time went, and whether
// the op-log append had already committed when the deadline fired.
type mutationClock struct {
	mu      sync.Mutex
	start   time.Time
	phaseAt time.Time
	phase   string
	trace   []string
	durable bool
}

func newMutationClock() *mutationClock {
	now := time.Now()
	return &mutationClock{start: now, phaseAt: now}
}

// enter closes the current phase (recording its duration) and opens the
// named one. Nil-safe so handlers keep working when run unwrapped.
func (c *mutationClock) enter(name string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.phase != "" {
		c.trace = append(c.trace, fmt.Sprintf("%s=%dms", c.phase, now.Sub(c.phaseAt).Milliseconds()))
	}
	c.phase = name
	c.phaseAt = now
}

// markDurable records that the mutation's op-log append committed: from
// this point a timeout must not tell the client to retry as if nothing
// were saved. Nil-safe.
func (c *mutationClock) markDurable() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.durable = true
}

// state snapshots the durable flag, the phase in flight, and the completed
// phase timings as a compact trace string.
func (c *mutationClock) state() (durable bool, phase, trace string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.durable, c.phase, strings.Join(c.trace, " ")
}

type mutationClockKey struct{}

// mutationClockFrom returns the request's clock, or nil when the handler
// runs outside boundedMutation (direct handler tests).
func mutationClockFrom(ctx context.Context) *mutationClock {
	c, _ := ctx.Value(mutationClockKey{}).(*mutationClock)
	return c
}

// mutationPhase marks the transition into a named phase. Nil-safe.
func mutationPhase(ctx context.Context, name string) {
	mutationClockFrom(ctx).enter(name)
}

// mutationDurable records that the op append committed. Nil-safe.
func mutationDurable(ctx context.Context) {
	mutationClockFrom(ctx).markDurable()
}

// bufferedMutationResponse buffers the handler's whole response so the
// wrapper can atomically decide, at the deadline, between the buffered
// response and an overload envelope; the handler goroutine never touches
// the real ResponseWriter. Writes after a timeout are discarded with
// http.ErrHandlerTimeout (mirroring net/http's TimeoutHandler).
type bufferedMutationResponse struct {
	mu       sync.Mutex
	header   http.Header
	body     bytes.Buffer
	status   int
	timedOut bool
}

func newBufferedMutationResponse() *bufferedMutationResponse {
	return &bufferedMutationResponse{header: http.Header{}}
}

// Header is only ever called from the handler goroutine; the wrapper reads
// the map solely in flushTo, which the done-channel close orders after the
// handler's last write.
func (b *bufferedMutationResponse) Header() http.Header { return b.header }

func (b *bufferedMutationResponse) WriteHeader(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timedOut || b.status != 0 {
		return
	}
	b.status = status
}

func (b *bufferedMutationResponse) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *bufferedMutationResponse) markTimedOut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.timedOut = true
}

func (b *bufferedMutationResponse) statusCode() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *bufferedMutationResponse) flushTo(w http.ResponseWriter) {
	dst := w.Header()
	for k, v := range b.header {
		dst[k] = v
	}
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(b.body.Bytes())
}

// boundedMutation wraps a discussion-mutation handler with the #168
// deadline: the handler runs on its own goroutine against a buffered
// response, and when the deadline fires first the client gets an explicit
// 503 + Retry-After instead of an open-ended hang. Panics are re-raised on
// the request goroutine so the recoverer middleware still handles them.
func (s *Server) boundedMutation(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		timeout := s.mutationTimeout
		if timeout <= 0 {
			timeout = defaultReviewMutationTimeout
		}
		clock := newMutationClock()
		ctx := context.WithValue(r.Context(), mutationClockKey{}, clock)
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		buf := newBufferedMutationResponse()
		done := make(chan struct{})
		panicked := make(chan any, 1)
		go func() {
			defer func() {
				if p := recover(); p != nil {
					panicked <- p
					return
				}
				close(done)
			}()
			next(buf, r.WithContext(ctx))
		}()

		finish := func() {
			// The handler completed. If our deadline fired while it was
			// finishing and it surfaced the dead context as a failure
			// (5xx, or the 499 the aggregate tail maps context errors
			// to), report the overload rather than a misleading
			// internal_error or client_closed.
			status := buf.statusCode()
			if ctx.Err() == context.DeadlineExceeded &&
				(status == 0 || status >= 500 || status == statusClientClosedRequest) {
				s.writeMutationOverloaded(w, r, clock, time.Since(clock.start))
				return
			}
			buf.flushTo(w)
			if elapsed := time.Since(clock.start); elapsed >= slowMutationLogThreshold {
				_, phase, trace := clock.state()
				log.WarnContext(r.Context(), "slow review mutation",
					"path", r.URL.Path, "elapsed_ms", elapsed.Milliseconds(),
					"last_phase", phase, "trace", trace)
			}
		}

		select {
		case p := <-panicked:
			panic(p)
		case <-done:
			finish()
		case <-ctx.Done():
			// Prefer a completed response over the timeout envelope when
			// both raced in.
			select {
			case <-done:
				finish()
				return
			default:
			}
			if ctx.Err() == context.Canceled {
				// The client went away; there is no one to answer. The
				// handler goroutine unwinds on its own via the context.
				return
			}
			buf.markTimedOut()
			s.writeMutationOverloaded(w, r, clock, timeout)
		}
	}
}

// writeMutationOverloaded emits the #168 overload envelope: 503 +
// Retry-After, with details.saved telling the client whether the op was
// durably appended before the deadline (a saved op must not be blindly
// retried; an unsaved one can be). Also logs the phase trace, which is the
// production diagnosis for where the time went.
func (s *Server) writeMutationOverloaded(w http.ResponseWriter, r *http.Request, clock *mutationClock, elapsed time.Duration) {
	durable, phase, trace := clock.state()
	log.ErrorContext(r.Context(), "review mutation timed out",
		"path", r.URL.Path, "elapsed_ms", elapsed.Milliseconds(),
		"saved", durable, "last_phase", phase, "trace", trace)
	w.Header().Set("Retry-After", "5")
	if durable {
		writeErrDetails(w, http.StatusServiceUnavailable, "server_overloaded",
			"The change was saved, but the server was too busy to build the response. Reload to see it.",
			map[string]any{"saved": true})
		return
	}
	writeErrDetails(w, http.StatusServiceUnavailable, "server_overloaded",
		"The server is under heavy load and the change was not saved. Retry shortly.",
		map[string]any{"saved": false})
}
