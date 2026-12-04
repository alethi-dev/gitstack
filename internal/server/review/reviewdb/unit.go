package reviewdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A unit of work's connection (docs/design/2026-10-24-storage-performance.md,
// Where a push's queries go). Statements a unit sends before it needs an
// answer ride together in one round trip: BEGIN goes out with the unit's
// first statement, and a write whose answer nothing waits for (later)
// goes out with the statement after it, or with COMMIT. Each statement still runs on its own, in order, in the one
// transaction, so what the unit reads and writes is what it was without
// the batching; only where an error is reported moves, to the call that
// sent it, wrapped as the statement it came from.
//
// The lock of the repo's row (writer.lock) is one of those writes: it
// goes out with the write after it, ahead of it, so the write still takes
// the lock first.

// queued is a statement waiting to ride with the next one: its SQL, its
// arguments, and how its error reads.
type queued struct {
	sql  string
	args []any
	wrap func(error) error
}

// unitConn is the querier of one unit of work: a pool connection, the
// statements waiting to be sent, and whether the transaction began.
type unitConn struct {
	conn *pgxpool.Conn
	// waiting are the statements not sent yet, in order: BEGIN until the
	// first statement, then the writes queued with later.
	waiting []queued
	// began: the batch with BEGIN went out on the connection, so a
	// deadline from here on is the unit's. sent: a statement went out,
	// so the transaction is open there and must end.
	began, sent bool
}

var _ querier = (*unitConn)(nil)

// beginUnit queues BEGIN on conn, to go out with the unit's first
// statement.
func beginUnit(conn *pgxpool.Conn) *unitConn {
	return &unitConn{conn: conn, waiting: []queued{{sql: "begin", wrap: func(err error) error {
		return fmt.Errorf("reviewdb: begin: %w", err)
	}}}}
}

// later queues a write whose answer the unit does not wait for: it goes
// out with the unit's next statement, or with COMMIT, and its error ends
// the unit there.
func (u *unitConn) later(sql string, wrap func(error) error, args ...any) {
	u.waiting = append(u.waiting, queued{sql: sql, args: args, wrap: wrap})
}

// send sends the waiting statements and then sql, in one batch when any
// wait, and returns the results to read sql's from; nil when none wait,
// for the caller to send sql alone. A waiting statement's failure ends the
// batch there and comes back as err, wrapped as that statement; a batch
// cut short by its context is the unit's, and is wrapped as no statement.
func (u *unitConn) send(ctx context.Context, sql string, args []any) (pgx.BatchResults, error) {
	if len(u.waiting) == 0 {
		u.sent = true
		return nil, nil
	}
	b := &pgx.Batch{}
	for _, q := range u.waiting {
		b.Queue(q.sql, q.args...)
	}
	b.Queue(sql, args...)
	waiting := u.waiting
	u.waiting = nil
	u.sent = true
	if waiting[0].sql == "begin" {
		u.began = true
	}
	br := u.conn.SendBatch(ctx, b)
	for _, q := range waiting {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return nil, fmt.Errorf("reviewdb: unit: %w", err)
			}
			return nil, q.wrap(err)
		}
	}
	return br, nil
}

// flush sends the writes waiting with later, alone, in one batch; nothing
// when none waits. A unit that sent nothing yet has nothing to flush: its
// BEGIN waits for a statement.
func (u *unitConn) flush(ctx context.Context) error {
	if len(u.waiting) == 0 || !u.sent {
		return nil
	}
	b := &pgx.Batch{}
	for _, q := range u.waiting {
		b.Queue(q.sql, q.args...)
	}
	waiting := u.waiting
	u.waiting = nil
	br := u.conn.SendBatch(ctx, b)
	for _, q := range waiting {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return fmt.Errorf("reviewdb: unit: %w", err)
			}
			return q.wrap(err)
		}
	}
	return br.Close()
}

func (u *unitConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	br, err := u.send(ctx, sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if br == nil {
		return u.conn.Exec(ctx, sql, args...)
	}
	tag, err := br.Exec()
	if cerr := br.Close(); err == nil {
		err = cerr
	}
	return tag, err
}

func (u *unitConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	br, err := u.send(ctx, sql, args)
	if err != nil {
		return nil, err
	}
	if br == nil {
		return u.conn.Query(ctx, sql, args...)
	}
	rows, err := br.Query()
	if err != nil {
		_ = br.Close()
		return nil, err
	}
	return &batchRows{Rows: rows, br: br}, nil
}

func (u *unitConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := u.Query(ctx, sql, args...)
	if err != nil {
		return errRow{err: err}
	}
	return firstRow{rows: rows}
}

// commit sends what still waits and COMMIT, in one batch. A unit that
// sent nothing and has nothing waiting but BEGIN commits nothing and
// sends nothing.
func (u *unitConn) commit(ctx context.Context) error {
	if !u.sent && len(u.waiting) == 1 {
		u.waiting = nil
		return nil
	}
	tag, err := u.Exec(ctx, "commit")
	if err != nil {
		return err
	}
	// A transaction a failed statement aborted answers COMMIT with
	// ROLLBACK, as pgx's own Commit reports.
	if tag.String() == "ROLLBACK" {
		return pgx.ErrTxCommitRollback
	}
	return nil
}

// rollback ends a transaction the unit opened; one that never went out
// needs nothing.
func (u *unitConn) rollback(ctx context.Context) error {
	u.waiting = nil
	if !u.sent {
		return nil
	}
	_, err := u.conn.Exec(ctx, "rollback")
	return err
}

// batchRows are the rows of a batch's last statement; Close ends the
// batch too.
type batchRows struct {
	pgx.Rows
	br pgx.BatchResults
}

func (r *batchRows) Close() {
	r.Rows.Close()
	_ = r.br.Close()
}

// firstRow is pgx's QueryRow over rows: the first row scanned,
// pgx.ErrNoRows when there is none.
type firstRow struct{ rows pgx.Rows }

func (r firstRow) Scan(dest ...any) error {
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// runUnit runs fn on a connection from pool as one unit of work: BEGIN
// goes out with fn's first statement, and COMMIT with whatever fn left
// waiting when it returns nil; ROLLBACK when it fails or panics.
// began reports whether the unit had a connection and sent its BEGIN,
// which tells a unit that could not start (no connection to be had) from
// one that ran too long.
func runUnit(ctx context.Context, pool *pgxpool.Pool, fn func(u *unitConn) error) (began bool, err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	u := beginUnit(conn)
	done := false
	defer func() {
		if !done {
			// fn panicked: end the transaction before the panic goes on.
			_ = u.rollback(ctx)
		}
		// A connection left inside a transaction (a rollback that failed)
		// is closed by the pool rather than reused.
		conn.Release()
	}()
	err = fn(u)
	if err == nil {
		err = u.commit(ctx)
	}
	if err != nil {
		// fn's error is the unit's; a rollback that fails too leaves the
		// connection inside the transaction, and Release closes it.
		_ = u.rollback(ctx)
	}
	done = true
	return u.began, err
}
