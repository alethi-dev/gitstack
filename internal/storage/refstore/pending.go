package refstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pending is one repo_push_pending row.
type Pending struct {
	ID   string
	Refs []Update
	// Env is the push's environment (PendingPush.Env); empty for a row
	// written before it was kept.
	Env     map[string]string
	Created time.Time
}

// PendingPushes lists the repo's pending pushes created more than
// olderThan ago, oldest first: the work the next lease holder finishes
// for a push whose post-receive never ran.
func (s *Store) PendingPushes(ctx context.Context, repoID string, olderThan time.Duration) ([]Pending, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT push, refs, env, created FROM repo_push_pending
		 WHERE repo_id = $1 AND created < now() - make_interval(secs => $2)
		 ORDER BY created, push`, repoID, olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("refstore: pending pushes of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Pending, error) {
		var p Pending
		var refs, env []byte
		if err := r.Scan(&p.ID, &refs, &env, &p.Created); err != nil {
			return p, err
		}
		if err := json.Unmarshal(refs, &p.Refs); err != nil {
			return p, err
		}
		return p, json.Unmarshal(env, &p.Env)
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: pending pushes of %s: %w", repoID, err)
	}
	return out, nil
}

// DeletePendingPushes removes finished pending pushes. Like every write of
// the repo's rows it needs the write lease.
func (s *Store) DeletePendingPushes(ctx context.Context, l Lease, ids []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("refstore: delete pending pushes of %s: %w", l.RepoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var lease leaseRow
	err = tx.QueryRow(ctx,
		`SELECT lease_holder, lease_epoch, lease_expires, clock_timestamp()
		 FROM repo_state WHERE repo_id = $1 FOR UPDATE`, l.RepoID).Scan(&lease.holder, &lease.epoch, &lease.expires, &lease.now)
	if err != nil {
		return s.whyNot(ctx, l.RepoID, ErrLeaseLost)
	}
	if !lease.live(l) {
		return lease.lost(l)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM repo_push_pending WHERE repo_id = $1 AND push = ANY($2)`, l.RepoID, ids); err != nil {
		return fmt.Errorf("refstore: delete pending pushes of %s: %w", l.RepoID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("refstore: delete pending pushes of %s: %w", l.RepoID, err)
	}
	return nil
}

// PendingPushRepos lists the repos, not deleted, that have a pending push
// created more than olderThan ago: the repos whose pushes a replay pass
// finishes when no write comes along to finish them.
func (s *Store) PendingPushRepos(ctx context.Context, olderThan time.Duration) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT p.repo_id FROM repo_push_pending p JOIN repo_state s USING (repo_id)
		 WHERE s.deleted_at IS NULL AND p.created < now() - make_interval(secs => $1)
		 ORDER BY p.repo_id`, olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("refstore: repos with pending pushes: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: repos with pending pushes: %w", err)
	}
	return out, nil
}
