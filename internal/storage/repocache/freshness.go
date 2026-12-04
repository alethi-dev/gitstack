package repocache

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// requestReuse bounds how long into a request its reads share a check
// (syncRead): work a request leaves running after it answers keeps its
// context, and must not read a cache checked long before.
const requestReuse = 5 * time.Second

// syncRead is a read's sync (Open), under the reads' freshness rule: a
// read sees every write the truth committed before the read began,
// except that on the server holding the repo's write, a read may lag
// that write's own in-flight commit.
//
// A sync that began reading the truth after the read arrived satisfies
// the rule, so a read that waited on another read's sync (syncs of a
// cache run one at a time) is served by it rather than asking Postgres
// again: a burst of reads of one repo, a page's parallel requests, costs
// one or two version checks. A read never reuses a check that began
// before it arrived, so a write committed on another server just before
// the read is always seen. The exception is the writing server's (sync
// does not sync a cache whose write keeps it): its reads see the cache
// the write moves, which can lag a transaction the commit step committed
// until git renames its refs, and, when git aborts a transaction the
// commit step had committed, until the write ends.
//
// The reads of one request (a context with a request memo, reqmemo)
// count as arriving when the request began, so they share one check:
// a page that runs a dozen git reads of a repo asks Postgres once, not a
// dozen times. A read then sees every write the truth committed before
// its request began, which is the rule for the request as a whole; a
// write another server commits while the request runs may show in one
// of its reads and not in an earlier one, as before. Past requestReuse
// into a request its reads arrive when they start again, and a cache
// marked dirty (a write's commit in flight or aborted, MarkStale) always
// syncs.
//
// A request's admission (Locker.Exists) reads the repo's state before
// any of its reads, so the first read's sync takes that read in place of
// its own, if it began after the read arrived: a fetch's admission and
// its sync cost one state read, not two.
//
// The look at the last check and the sync it may lead to are under one
// hold of syncMu. Were the lock let go between them, the other reads
// waiting on it could each look before the first of them synced, find
// the same old check, and each sync.
func (m *Manager) syncRead(ctx context.Context, c *cache) error {
	arrived := time.Now()
	if started, ok := reqmemo.Started(ctx); ok && started.Before(arrived) && arrived.Sub(started) < requestReuse {
		arrived = started
	}
	if m.afterArrive != nil {
		m.afterArrive(c.repoID)
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	admitted := c.takeAdmitted()
	if c.checked.After(arrived) && !c.isDirty() {
		return nil
	}
	if admitted != nil && admitted.at.Before(arrived) {
		admitted = nil
	}
	_, err := m.syncHeld(ctx, c, nil, admitted)
	return err
}

// Prime checks, in one read of their states, the caches a request is
// about to read: a page over many repos (the dashboard, the queue's
// badge) then asks Postgres once, not once a repo. Each state is kept on
// its repo's cache as an admission's is (noteAdmitted), and the repo's
// first read of the request takes it in place of its own (syncRead), by
// the same rule: only a read that arrived no later than the state's read
// began may take it. A request's reads arrive when the request began, so
// Prime does something only in a request (a context with a request memo,
// within requestReuse of its start); elsewhere each read checks for
// itself, and Prime reads nothing.
//
// It leaves out the repos this server has no cache of (it makes none:
// their first read fills one, and the fill's snapshot reads the state)
// and those a sync already checked since the request began, which the
// request's reads take as they are; when at most one repo is left it
// reads nothing, since that repo's read checks it as cheaply. A repo the truth has no row for gets
// no state, and its read refuses it as before; a deleted one's state
// says so, and its read refuses it as before. A failed read of the states
// is returned and kept nowhere: the reads then check each repo
// themselves.
func (m *Manager) Prime(ctx context.Context, repoIDs []string) error {
	started, ok := reqmemo.Started(ctx)
	if !ok || time.Since(started) >= requestReuse {
		return nil
	}
	var ids []string
	for _, id := range repoIDs {
		if m.uncheckedSince(id, started) {
			ids = append(ids, id)
		}
	}
	if len(ids) < 2 {
		// One repo's read checks it as cheaply itself.
		return nil
	}
	at := time.Now()
	states, err := m.opts.Refs.States(ctx, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if st, ok := states[id]; ok {
			m.noteAdmitted(id, st, at)
		}
	}
	return nil
}

// uncheckedSince reports whether a read of repoID arriving at since would
// check the truth: this server has its cache, and no sync checked it
// since (or it is dirty). A sync running now holds syncMu; the repo then
// counts as unchecked rather than waiting on it, since Prime only saves
// queries and must never hold a page up.
func (m *Manager) uncheckedSince(repoID string, since time.Time) bool {
	m.mu.Lock()
	c := m.caches[repoID]
	m.mu.Unlock()
	if c == nil {
		return false
	}
	if !c.syncMu.TryLock() {
		return true
	}
	defer c.syncMu.Unlock()
	return !c.checked.After(since) || c.isDirty()
}
