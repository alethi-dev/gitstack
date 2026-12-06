// Package cirequests is the durable queue of check requests GitStack
// sends its builders (docs/design/2026-12-05-policy-star-checks.md,
// Request and result; checks.go). A request is written before anything is
// sent and a cluster job delivers it: ClaimCheckRequests takes due
// requests under a lease, so one server sends each and a server that dies
// mid-delivery leaves them due again. The ci_build_requests rows of the
// builds a land once started are read only by Sent and LastDelivery:
// builders now run only what policy.star asks for.
package cirequests

import (
	"context"
	"database/sql"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// States.
const (
	StatePending = "pending"
	StateFailed  = "failed"
)

// Lifetime is how long a request is tried before it fails for good.
const Lifetime = 24 * time.Hour

// Lease is how long a claimed request is held by the server delivering it.
const Lease = 2 * time.Minute

// Store is the queue on the app database.
type Store struct {
	q, qw *db.Queries
	wdb   *sql.DB
	now   func() time.Time
}

// NewStore binds the queue to the app database's read and write pools.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB), wdb: writeDB, now: time.Now}
}

// LockStack takes the check planner's lock on repoID's stack, waiting
// while another holder, on this server or another, has it: the planner
// reads a stack, decides and sends under it, so no plan made from a stack
// read before another's sends can cancel what that plan asked for, and
// no two plans ask for the same checks. unlock lets it go; it is a
// Postgres advisory lock held by an open transaction, so a server that
// dies lets it go with its connection.
func (s *Store) LockStack(ctx context.Context, repoID, stack string) (unlock func(), err error) {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := s.qw.WithTx(tx).LockCheckStack(ctx, "check-plan:"+repoID+":"+stack); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return func() { _ = tx.Rollback() }, nil
}

// WithClock sets the store's clock, for tests.
func (s *Store) WithClock(now func() time.Time) *Store { s.now = now; return s }

// Backoff is the wait before attempt n+1 after n failed: 30s doubling, at
// most an hour.
func Backoff(attempt int) time.Duration {
	d := 30 * time.Second
	for i := 1; i < attempt && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}

// Sent reports whether integrationID was sent a request for sha: a check
// request (or an older build request) delivered, or tried at least once.
func (s *Store) Sent(ctx context.Context, integrationID, sha string) (bool, error) {
	return s.q.CIRequestSentForCommit(ctx, db.CIRequestSentForCommitParams{IntegrationID: integrationID, SHA: sha})
}
