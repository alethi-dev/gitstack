package refstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RepoInfo is one repo as the storage jobs see it.
type RepoInfo struct {
	ID      string
	Version int64
	Deleted bool
}

// Repos lists every repo with a row, deleted ones included, by id: what
// the storage jobs walk.
func (s *Store) Repos(ctx context.Context) ([]RepoInfo, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT repo_id, version, deleted_at IS NOT NULL FROM repo_state ORDER BY repo_id`)
	if err != nil {
		return nil, fmt.Errorf("refstore: repos: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RepoInfo, error) {
		var ri RepoInfo
		err := r.Scan(&ri.ID, &ri.Version, &ri.Deleted)
		return ri, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: repos: %w", err)
	}
	return out, nil
}

// RecentlyWritten lists the live repos that have packs, the most recently
// written first: by the newest pack each has, whose name ends in its
// upload's ULID, which sorts by time. A compaction's pack counts as a
// write. Repos with no pack are left out. The ids are the repos' own, not
// their stores'.
func (s *Store) RecentlyWritten(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT coalesce(m.repo_id, p.repo_id) FROM repo_packs p JOIN repo_state r USING (repo_id)
		  LEFT JOIN repo_stores m ON m.store_id = p.repo_id
		  WHERE r.deleted_at IS NULL
		  GROUP BY 1
		  ORDER BY max(split_part(p.file, '-', 2) COLLATE "C") DESC, 1`)
	if err != nil {
		return nil, fmt.Errorf("refstore: recently written repos: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: recently written repos: %w", err)
	}
	return ids, nil
}
