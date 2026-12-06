// Package policyevals is the queue of stacks whose policy.star the server
// runs again in the background (docs/design/2026-12-05-policy-star-checks.md,
// decision 3, and Which commit, and when): after a stack push, a move of
// its ready line, a new result of a per-review check, or a finding's
// dismissal. One row a stack, so a burst of events on a stack is one
// evaluation; a cluster job claims due rows under a lease (httpapi's
// policy-eval job), so a server that dies mid-pass leaves them due again.
// LGTMs never queue one: the script never reads them.
package policyevals

import (
	"context"
	"database/sql"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Lease is how long a claimed evaluation is held by the server running it.
const Lease = 2 * time.Minute

// Eval is one claimed evaluation: a stack, and the count of events it
// was claimed at (Finish tells an event that came during the pass apart).
type Eval struct {
	RepoID string
	Stack  string
	gen    int64
}

// Store is the queue on the app database.
type Store struct {
	q, qw *db.Queries
	now   func() time.Time
	// wake, when set, is told an evaluation was queued in this process.
	wake func()
}

// NewStore binds the queue to the app database's read and write pools.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB), now: time.Now}
}

// WithClock sets the store's clock, for tests.
func (s *Store) WithClock(now func() time.Time) *Store { s.now = now; return s }

// OnEnqueue sets what an Enqueue in this process wakes (the job, so it
// runs now rather than at its next interval).
func (s *Store) OnEnqueue(wake func()) { s.wake = wake }

// Enqueue asks for an evaluation of stack in repoID now. A nil store
// queues nothing.
func (s *Store) Enqueue(ctx context.Context, repoID, stack string) error {
	if s == nil || repoID == "" || stack == "" {
		return nil
	}
	if err := s.qw.EnqueuePolicyEval(ctx, db.EnqueuePolicyEvalParams{RepoID: repoID, Stack: stack, DueAt: s.now().UTC()}); err != nil {
		return err
	}
	if s.wake != nil {
		s.wake()
	}
	return nil
}

// Claim takes up to max due evaluations for this server under Lease.
func (s *Store) Claim(ctx context.Context, max int) ([]Eval, error) {
	now := s.now().UTC()
	rows, err := s.qw.ClaimPolicyEvals(ctx, db.ClaimPolicyEvalsParams{
		LeaseUntil: sql.NullTime{Time: now.Add(Lease), Valid: true}, Now: now, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	out := make([]Eval, 0, len(rows))
	for _, r := range rows {
		out = append(out, Eval{RepoID: r.RepoID, Stack: r.Stack, gen: r.Gen})
	}
	return out, nil
}

// Finish records a claimed evaluation as done. With next set, the stack
// is evaluated again then (the planner holds cancels until a ready line's
// undo window ends). An event that came during the pass leaves the row
// due at once, whatever next says: the next pass sees it.
func (s *Store) Finish(ctx context.Context, e Eval, next time.Time) error {
	if next.IsZero() {
		if err := s.qw.DropPolicyEval(ctx, db.DropPolicyEvalParams{RepoID: e.RepoID, Stack: e.Stack, Gen: e.gen}); err != nil {
			return err
		}
		// Gone when no event came; else the row is due and only its
		// lease is left to let go of.
		next = s.now().UTC()
	}
	return s.qw.ReleasePolicyEval(ctx, db.ReleasePolicyEvalParams{RepoID: e.RepoID, Stack: e.Stack, Gen: e.gen, NextAt: next.UTC()})
}
