package repocache

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// writeQueue is this server's line for one repo's write lease
// (docs/design/2026-10-17-cloud-storage.md, open question 5): a write
// waits here behind the server's own write on the repo, so only the write
// at the head asks Postgres for the lease, and the others do not poll it.
// It is an optimization; the lease is what keeps writes apart.
type writeQueue struct {
	// slot has room for one: holding it is being at the head.
	slot chan struct{}

	mu sync.Mutex
	// head is the holding of the write at the head once it has the lease.
	head *hold
	// n counts the writes in the line, the head included, under
	// Manager.mu; the line is dropped at zero.
	n int
}

// queueCheck is how often a write in line looks at the head's lease. A
// head that lost its lease (renewals failing, a lease taken over) may
// never end, and must not hold up the writes behind it: they leave the
// line and wait on the lease in Postgres instead.
const queueCheck = 250 * time.Millisecond

// joinQueue waits until the write is at the head of repoID's line on
// this server, or the head lost its lease, or ctx ends. head is the line
// when the write is at its head, nil when it left the line behind a lost
// head. leave gives the place up; call it once the write's lease is
// released.
func (m *Manager) joinQueue(ctx context.Context, repoID string) (head *writeQueue, leave func(), err error) {
	m.mu.Lock()
	q := m.queues[repoID]
	if q == nil {
		q = &writeQueue{slot: make(chan struct{}, 1)}
		m.queues[repoID] = q
	}
	q.n++
	m.mu.Unlock()

	t := time.NewTimer(queueCheck)
	defer t.Stop()
	for {
		select {
		case q.slot <- struct{}{}:
			return q, func() {
				q.setHead(nil)
				<-q.slot
				m.leaveQueue(repoID, q)
			}, nil
		case <-ctx.Done():
			m.leaveQueue(repoID, q)
			return nil, nil, fmt.Errorf("repocache: waiting for the write lease on %s: %w", repoID, ctx.Err())
		case <-t.C:
			if h := q.headHold(); h != nil && h.Err() != nil {
				// Not at the head: setHead is a no-op for this write.
				return nil, func() { m.leaveQueue(repoID, q) }, nil
			}
			t.Reset(queueCheck)
		}
	}
}

func (m *Manager) leaveQueue(repoID string, q *writeQueue) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q.n--
	if q.n == 0 && m.queues[repoID] == q {
		delete(m.queues, repoID)
	}
}

func (q *writeQueue) setHead(h *hold) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.head = h
	q.mu.Unlock()
}

func (q *writeQueue) headHold() *hold {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.head
}
