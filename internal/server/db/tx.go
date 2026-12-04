package db

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"time"
)

// txAttempts is how many times Tx runs a transaction that keeps losing to
// concurrent ones: the first run and up to three retries.
const txAttempts = 4

// txBackoff is the longest a first retry waits before it runs again; each
// later retry may wait twice as long as the one before. The wait is random,
// so two transactions that lost to each other do not run again in step and
// lose again.
const txBackoff = 5 * time.Millisecond

// Tx runs fn inside a transaction against the sqlc query layer. The
// transaction commits when fn returns nil and rolls back when fn
// returns an error or panics.
//
// Each transaction is serializable, and one that fails because a
// concurrent transaction made it impossible to serialize (a serialization
// failure or a deadlock) runs again, up to three more times. That keeps
// what SQLite's single writer gave the app's read-then-write transactions
// (docs/design/2026-10-30-app-tables-to-postgres.md, code that assumes one
// writer). Each retry first waits a random moment (up to txBackoff,
// doubling), and each attempt is bounded by TxTimeout.
//
// So fn must be safe to run more than once: it has no effect outside the
// transaction, and a value it hands back to the caller is reset at its
// start (or assigned only after Tx returns nil), never left from an
// earlier attempt.
func Tx(ctx context.Context, sqlDB *sql.DB, fn func(q *Queries) error) error {
	var err error
	for attempt := range txAttempts {
		if attempt > 0 && !pause(ctx, attempt) {
			return err
		}
		if err = tx(ctx, sqlDB, fn); !retryable(err) {
			return err
		}
	}
	return err
}

// pause waits a random moment before retry number attempt, and reports
// false when ctx ends first.
func pause(ctx context.Context, attempt int) bool {
	wait := rand.N(txBackoff << (attempt - 1))
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// tx is one attempt at Tx's transaction.
func tx(ctx context.Context, sqlDB *sql.DB, fn func(q *Queries) error) error {
	t, err := sqlDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = t.Rollback() }()
	if err := fn(New(t)); err != nil {
		return err
	}
	if err := t.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}
