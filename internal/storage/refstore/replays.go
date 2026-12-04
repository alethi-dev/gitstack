package refstore

import (
	"context"
	"fmt"
	"time"
)

// ReplayHealth is what the storage core's server_health reading and its
// operator views read of the pending pushes (repo_push_pending) every
// minute: the pushes whose post-receive work never ran and that the
// replay has not finished yet (docs/design/2026-10-17-cloud-storage.md,
// "A push").
type ReplayHealth struct {
	// Waiting counts the pending pushes of live repos created more than
	// the olderThan asked for ago, and Repos the repos they belong to.
	Waiting int
	Repos   int
	// Oldest is how long the oldest of them has waited; zero with none.
	Oldest time.Duration
}

// ReplayHealth reads the pending pushes of live repos older than
// olderThan, in one round trip over a table that holds a row per
// unfinished push only. A push young enough that its own writer may
// still be running post-receive is left out: the replay leaves it alone
// too (repocache.DefaultReplayAfter).
func (s *Store) ReplayHealth(ctx context.Context, olderThan time.Duration) (ReplayHealth, error) {
	var (
		h      ReplayHealth
		oldest float64
	)
	err := s.pool.QueryRow(ctx,
		`SELECT count(*), count(DISTINCT p.repo_id),
		        coalesce(max(extract(epoch FROM clock_timestamp() - p.created)), 0)::float8
		   FROM repo_push_pending p JOIN repo_state s USING (repo_id)
		  WHERE s.deleted_at IS NULL AND p.created < now() - make_interval(secs => $1)`, olderThan.Seconds()).
		Scan(&h.Waiting, &h.Repos, &oldest)
	if err != nil {
		return ReplayHealth{}, fmt.Errorf("refstore: replay health: %w", err)
	}
	h.Oldest = time.Duration(max(oldest, 0) * float64(time.Second))
	return h, nil
}

// PendingCount is one repo's pending pushes past the replay's delay.
type PendingCount struct {
	Pushes int
	// Oldest is when the oldest of them was made.
	Oldest time.Time
}

// PendingPushCounts counts each live repo's pending pushes created more
// than olderThan ago, in one query: the repos with none are left out.
func (s *Store) PendingPushCounts(ctx context.Context, olderThan time.Duration) (map[string]PendingCount, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT p.repo_id, count(*), min(p.created)
		   FROM repo_push_pending p JOIN repo_state s USING (repo_id)
		  WHERE s.deleted_at IS NULL AND p.created < now() - make_interval(secs => $1)
		  GROUP BY p.repo_id`, olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("refstore: pending push counts: %w", err)
	}
	defer rows.Close()
	out := map[string]PendingCount{}
	for rows.Next() {
		var (
			id string
			c  PendingCount
		)
		if err := rows.Scan(&id, &c.Pushes, &c.Oldest); err != nil {
			return nil, fmt.Errorf("refstore: pending push counts: %w", err)
		}
		out[id] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("refstore: pending push counts: %w", err)
	}
	return out, nil
}
