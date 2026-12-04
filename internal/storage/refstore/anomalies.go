package refstore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AnomalyDeleteNotApplied is a delete that committed in Postgres while git
// left the ref in the cache at its old value. The ref is gone from the
// truth; Anomaly.Old is the value to restore by hand if the delete was not
// meant.
const AnomalyDeleteNotApplied = "delete-not-applied"

// AnomalyUsedAfterDelete is a repo due for purge whose bucket prefix holds
// a file newer than the delete this database remembers: the repo was used
// after it, most likely restored in a history this database lost (a
// Postgres restore). The purge refuses while it is open; resolving it is
// the operator's word that the delete stands, and the purge goes ahead.
const AnomalyUsedAfterDelete = "used-after-delete"

// Anomaly is a ref change that may have lost data. Recording one changes
// no ref; the integrity check reports every unresolved one.
type Anomaly struct {
	ID     int64
	RepoID string
	Name   string
	Old    string
	Kind   string
	Detail string
	Seen   time.Time
}

// RecordAnomaly stores a.
func (s *Store) RecordAnomaly(ctx context.Context, a Anomaly) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO repo_ref_anomalies (repo_id, name, old_target, kind, detail) VALUES ($1, $2, $3, $4, $5)`,
		a.RepoID, a.Name, nullable(a.Old), a.Kind, a.Detail)
	if err != nil {
		return fmt.Errorf("refstore: record anomaly on %s %s: %w", a.RepoID, a.Name, err)
	}
	return nil
}

// Anomalies lists repo's unresolved anomalies, oldest first.
func (s *Store) Anomalies(ctx context.Context, repoID string) ([]Anomaly, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, repo_id, name, coalesce(old_target, ''), kind, detail, seen
		 FROM repo_ref_anomalies WHERE repo_id = $1 AND resolved_at IS NULL ORDER BY id`, repoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: anomalies of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Anomaly, error) {
		var a Anomaly
		err := r.Scan(&a.ID, &a.RepoID, &a.Name, &a.Old, &a.Kind, &a.Detail, &a.Seen)
		return a, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: anomalies of %s: %w", repoID, err)
	}
	return out, nil
}

// AnomalyState reports whether repo has an open anomaly of kind, and
// whether it has a resolved one.
func (s *Store) AnomalyState(ctx context.Context, repoID, kind string) (open, resolved bool, err error) {
	if err := s.pool.QueryRow(ctx,
		`SELECT coalesce(bool_or(resolved_at IS NULL), false), coalesce(bool_or(resolved_at IS NOT NULL), false)
		 FROM repo_ref_anomalies WHERE repo_id = $1 AND kind = $2`, repoID, kind).Scan(&open, &resolved); err != nil {
		return false, false, fmt.Errorf("refstore: anomalies of %s: %w", repoID, err)
	}
	return open, resolved, nil
}

// ResolveAnomaly marks one anomaly handled, once an operator has restored
// the ref or confirmed the delete.
func (s *Store) ResolveAnomaly(ctx context.Context, repoID string, id int64) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE repo_ref_anomalies SET resolved_at = now() WHERE repo_id = $1 AND id = $2 AND resolved_at IS NULL`, repoID, id)
	if err != nil {
		return fmt.Errorf("refstore: resolve anomaly %d on %s: %w", id, repoID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("refstore: no open anomaly %d on %s", id, repoID)
	}
	return nil
}
