package githubinbound

import "sync/atomic"

// BackfillCounter is a monotonic tally of reconcile backfills: terminal check
// results the poll landed because the webhook path had not. The server_health
// emitter reads the running total (via Poller.BackfillTotal) and charts its
// per-interval delta as the webhook-miss rate.
//
// Every method is safe on a nil pointer -- Incr and Load no-op / return 0 -- so
// a Poller built without a counter (tests, or a server with no collector wired)
// simply does not count, mirroring the nil-safe analytics.Client precedent.
type BackfillCounter struct {
	n atomic.Uint64
}

// NewBackfillCounter returns a ready counter starting at 0.
func NewBackfillCounter() *BackfillCounter { return &BackfillCounter{} }

// Incr adds one backfill to the running total.
func (c *BackfillCounter) Incr() {
	if c == nil {
		return
	}
	c.n.Add(1)
}

// Load reads the running total.
func (c *BackfillCounter) Load() uint64 {
	if c == nil {
		return 0
	}
	return c.n.Load()
}

// checkTerminal reports whether GitHub considers a check final: a completed
// check-run, or a status carrying a settled state. It is the inverse of
// Classify's running outcome (rollup.go), so "done" means the same thing to
// the backstop as it does to the rolled-up commit state.
func checkTerminal(c Check) bool { return Classify(c) != OutcomeRunning }

// isBackfill reports whether upserting incoming counts as a reconcile backfill:
// the poll is about to land a terminal result the webhook path missed. That is
// true when the incoming check is terminal AND the local row is either absent
// (found=false) or itself still non-terminal. A terminal-incoming over an
// already-terminal-local row is a no-op re-pull, not a backfill.
func isBackfill(incoming, prev Check, found bool) bool {
	if !checkTerminal(incoming) {
		return false
	}
	return !found || !checkTerminal(prev)
}

// checkStaleness describes how stale the local state was when a backfill landed,
// for the per-backfill log line: "absent" when there was no local row, otherwise
// the lingering non-terminal local state (kind + status/conclusion).
func checkStaleness(prev Check, found bool) string {
	if !found {
		return "absent"
	}
	if prev.Kind == "status" {
		if prev.Conclusion == "" {
			return "status pending"
		}
		return "status " + prev.Conclusion
	}
	if prev.Status == "" {
		return "check_run pending"
	}
	return "check_run " + prev.Status
}
