package reviewdb

import (
	"context"
	"fmt"
	"time"
)

// LaneRepos are the repos (by the key their rows have) where owner's lane
// has a review they would still look for: an open one, or one landed at or
// after since. One query, across repos, on reviews_by_lane_owner.
func (db *DB) LaneRepos(ctx context.Context, owner string, since time.Time) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	// landed_at is RFC 3339 in UTC, as every land writes it, so it orders
	// as text.
	rows, err := db.pool.Query(ctx,
		`SELECT DISTINCT repo_id FROM reviews
		 WHERE branch LIKE '@%' AND split_part(branch, '/', 1) = '@' || $1
		   AND (status = 'open' OR (status = 'landed' AND record->>'landed_at' >= $2))`,
		owner, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: lane repos: %w", err))
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, transient(fmt.Errorf("reviewdb: lane repos: %w", err))
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, transient(fmt.Errorf("reviewdb: lane repos: %w", err))
	}
	return out, nil
}

// LaneRepos is DB.LaneRepos on the connected database; store.ErrUnavailable
// while Connect has not reached it.
func (c *Conn) LaneRepos(ctx context.Context, owner string, since time.Time) ([]string, error) {
	db, err := c.DB()
	if err != nil {
		return nil, err
	}
	return db.LaneRepos(ctx, owner, since)
}
