package reviewdb

import (
	"context"
	"fmt"
	"time"
)

// ReviewActivity is how many reviews, on every repo, were created and how
// many landed at or after a time, for the usage ping.
type ReviewActivity struct {
	Created, Landed int64
}

// ReviewActivity counts the reviews of every repo created, and those
// landed, at or after since. One scan of reviews; the usage ping runs it
// once a day.
func (db *DB) ReviewActivity(ctx context.Context, since time.Time) (ReviewActivity, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	// created and landed_at are RFC 3339 in UTC, as every writer stamps
	// them, so they order as text.
	cutoff := since.UTC().Format(time.RFC3339)
	var a ReviewActivity
	err := db.pool.QueryRow(ctx,
		`SELECT count(*) FILTER (WHERE created >= $1),
		        count(*) FILTER (WHERE status = 'landed' AND record->>'landed_at' >= $1)
		 FROM reviews`, cutoff).Scan(&a.Created, &a.Landed)
	if err != nil {
		return ReviewActivity{}, transient(fmt.Errorf("reviewdb: review activity: %w", err))
	}
	return a, nil
}

// ReviewActivity is DB.ReviewActivity on the connected database;
// store.ErrUnavailable while Connect has not reached it.
func (c *Conn) ReviewActivity(ctx context.Context, since time.Time) (ReviewActivity, error) {
	db, err := c.DB()
	if err != nil {
		return ReviewActivity{}, err
	}
	return db.ReviewActivity(ctx, since)
}
