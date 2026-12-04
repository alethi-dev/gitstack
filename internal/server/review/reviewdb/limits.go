package reviewdb

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Deadlines (docs/design/2026-10-20-review-data-in-postgres.md, Code
// shape). Review data is read and written under the repo lock and on a
// push's path, so a Postgres that hangs must refuse fast rather than hold
// either open.
const (
	// QueryTimeout bounds each read made outside a unit of work.
	QueryTimeout = 2 * time.Second
	// ApplyTimeout bounds a whole unit of work, from BEGIN to COMMIT.
	ApplyTimeout = 5 * time.Second
	// connectTimeout bounds each new connection the pool dials.
	connectTimeout = 2 * time.Second
)

// limited runs every statement of q under a deadline: timeout from the
// call, outside a unit of work, or the unit's deadline inside one, whatever
// context the caller passes. A transient failure comes back as
// store.ErrUnavailable (wrapping the driver's error).
type limited struct {
	q        querier
	timeout  time.Duration
	deadline time.Time
}

var _ querier = limited{}

func (l limited) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if !l.deadline.IsZero() {
		return context.WithDeadline(ctx, l.deadline)
	}
	return context.WithTimeout(ctx, l.timeout)
}

func (l limited) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	ctx, cancel := l.bound(ctx)
	defer cancel()
	tag, err := l.q.Exec(ctx, sql, args...)
	return tag, transient(err)
}

// Query returns rows whose Close ends the deadline, so the caller reads
// them under it.
func (l limited) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	ctx, cancel := l.bound(ctx)
	rows, err := l.q.Query(ctx, sql, args...)
	if err != nil {
		cancel()
		return nil, transient(err)
	}
	return &boundRows{Rows: rows, cancel: cancel}, nil
}

// QueryRow returns a row whose Scan ends the deadline.
func (l limited) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	ctx, cancel := l.bound(ctx)
	return boundRow{row: l.q.QueryRow(ctx, sql, args...), cancel: cancel}
}

// boundRows are rows read under a deadline that Close releases. Every
// reader closes its rows (defer rows.Close, or pgx.CollectRows).
type boundRows struct {
	pgx.Rows
	cancel context.CancelFunc
}

func (r *boundRows) Close() {
	r.Rows.Close()
	r.cancel()
}

func (r *boundRows) Err() error { return transient(r.Rows.Err()) }

type boundRow struct {
	row    pgx.Row
	cancel context.CancelFunc
}

func (r boundRow) Scan(dest ...any) error {
	defer r.cancel()
	return transient(r.row.Scan(dest...))
}

// unavailableError is a transient failure: store.ErrUnavailable, and the
// driver's error behind it for the log.
type unavailableError struct{ err error }

func (e *unavailableError) Error() string {
	return store.ErrUnavailable.Error() + ": " + e.err.Error()
}

func (e *unavailableError) Unwrap() []error { return []error{store.ErrUnavailable, e.err} }

// transient marks err as store.ErrUnavailable when it says Postgres could
// not answer (a deadline, a connection that failed or dropped, a server
// shutting down or out of connections) and returns any other error as it
// is. A caller's own cancellation stays context.Canceled: the caller gave
// up, Postgres did not fail.
//
// Any context.DeadlineExceeded counts, the caller's own deadline included:
// the error cannot tell this package's deadline from one the caller set. A
// handler with a deadline of its own checks its ctx.Err() before taking
// ErrUnavailable as an outage (as httpapi's mutation_deadline.go does), so
// its own timeout keeps its own answer.
func transient(err error) error {
	if err == nil || errors.Is(err, store.ErrUnavailable) || !isTransient(err) {
		return err
	}
	return &unavailableError{err: err}
}

func isTransient(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err) || pgconn.SafeToRetry(err) {
		return true
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case len(pgErr.Code) == 5 && pgErr.Code[:2] == "08": // connection exception
			return true
		case pgErr.Code == "57P01", pgErr.Code == "57P02", pgErr.Code == "57P03": // admin or crash shutdown, cannot connect now
			return true
		case pgErr.Code == "53300": // too many connections
			return true
		case pgErr.Code == "57014": // query canceled (by the deadline)
			return true
		}
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// isUniqueViolation reports whether err is Postgres refusing a row a
// unique index already holds.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
