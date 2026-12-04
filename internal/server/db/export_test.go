package db

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// ClearsMemo is clearsMemo, for the external tests.
var ClearsMemo = clearsMemo

// ExecIn runs query on the transaction q runs in, as a db.Tx closure's raw
// statement does.
func ExecIn(ctx context.Context, q *Queries, query string) error {
	_, err := q.db.ExecContext(ctx, query)
	return err
}

// ShortenTimeouts sets the pools' deadlines for the rest of t. It must not
// run in parallel with other tests of the package.
func ShortenTimeouts(t *testing.T, query, tx time.Duration) {
	t.Helper()
	prev := timeouts
	timeouts.query, timeouts.tx = query, tx
	t.Cleanup(func() { timeouts = prev })
}

// MigrateDownTo runs the app migrations down to version.
func MigrateDownTo(ctx context.Context, sqlDB *sql.DB, version int64) error {
	p, err := provider(sqlDB)
	if err != nil {
		return err
	}
	_, err = p.DownTo(ctx, version)
	return err
}
