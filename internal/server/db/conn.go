package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// The app pools are database/sql over pgx (stdlib), wrapped so that each
// statement, whoever runs it and on any context:
//
//   - waits at most QueryTimeout for a connection: database/sql leaves the
//     cap to pgx's pool and takes each connection from it through
//     connector.Connect, under that deadline, so a saturated pool fails
//     the statement rather than queueing it without end;
//   - runs under a deadline: QueryTimeout from the call outside a
//     transaction, rows read included, or the transaction's deadline
//     (TxTimeout from its BEGIN) inside one;
//   - when it writes, clears the request's memo of app lookups and is
//     reported to the pool's write watchers once it is done, and again
//     when its transaction commits (memoclear.go, watchwrites.go).
//
// The spans and the request's counts come from the pgx tracer each pool
// sets (pgtrace), which sees every round trip, BEGIN and COMMIT included.

// timeouts are the deadlines the pools apply: QueryTimeout and TxTimeout,
// unless a test shortens them.
var timeouts = struct{ query, tx time.Duration }{QueryTimeout, TxTimeout}

// connector hands out pgx's pooled connections wrapped. Closing the
// *sql.DB closes the pool (database/sql closes a connector that is an
// io.Closer).
type connector struct {
	inner driver.Connector
	pool  *pgxpool.Pool
	drv   appDriver
}

func newConnector(pool *pgxpool.Pool) *connector {
	inner := stdlib.GetPoolConnector(pool)
	return &connector{inner: inner, pool: pool, drv: appDriver{Driver: inner.Driver(), watch: &writeWatch{}, pool: pool, waits: &waitCounts{}}}
}

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	// database/sql asks for a connection for each statement or
	// transaction (it keeps none idle); taking one from pgx's pool waits
	// while every connection is lent out, so the wait has the statement's
	// deadline.
	actx, cancel := context.WithTimeout(ctx, timeouts.query)
	defer cancel()
	full := c.pool.Stat().AcquiredConns() >= c.pool.Config().MaxConns
	began := time.Now()
	conn, err := c.inner.Connect(actx)
	if full {
		c.drv.waits.n.Add(1)
		c.drv.waits.nanos.Add(int64(time.Since(began)))
		if errors.Is(err, context.DeadlineExceeded) && actx.Err() != nil && ctx.Err() == nil {
			c.drv.waits.timedOut.Add(1)
		}
	}
	if err != nil {
		return nil, err
	}
	pc, ok := conn.(pgxConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("pgx conn %T lacks a method database/sql uses", conn)
	}
	return &appConn{pgxConn: pc, watch: c.drv.watch}, nil
}

func (c *connector) Driver() driver.Driver { return c.drv }

// Close closes the pool.
func (c *connector) Close() error {
	c.pool.Close()
	return nil
}

// appDriver is the driver an app pool reports (sql.DB.Driver), which
// carries the pool's write watchers to WatchWrites and its pgx pool to
// Stats.
type appDriver struct {
	driver.Driver
	watch *writeWatch
	pool  *pgxpool.Pool
	waits *waitCounts
}

// waitCounts are a pool's acquires that found every connection lent out,
// and how long they waited, for Stats. pgx's own empty-acquire counts
// also count an acquire that dialed a new connection, which is no wait
// for a free one.
type waitCounts struct {
	n, nanos, timedOut atomic.Int64
}

// pgxConn is every optional driver interface database/sql looks for that
// pgx's stdlib conn implements. appConn embeds it so wrapping a conn hides
// none of them; CheckNamedValue matters most, as it lets pgx take
// arguments database/sql would otherwise refuse (a TextList).
type pgxConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.NamedValueChecker
	driver.SessionResetter
}

// appConn is one connection of an app pool. A connection runs one thing at
// a time, so its fields need no lock.
type appConn struct {
	pgxConn
	watch *writeWatch
	// tx is the transaction open on the connection, if any.
	tx openTx
}

// bound is ctx under the statement's deadline: the open transaction's, or
// QueryTimeout from now.
func (c *appConn) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if !c.tx.deadline.IsZero() {
		return context.WithDeadline(ctx, c.tx.deadline)
	}
	return context.WithTimeout(ctx, timeouts.query)
}

func (c *appConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	bctx, cancel := c.bound(ctx)
	defer cancel()
	res, err := c.pgxConn.ExecContext(bctx, query, args)
	c.done(ctx, query)
	return res, err
}

func (c *appConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	bctx, cancel := c.bound(ctx)
	rows, err := c.pgxConn.QueryContext(bctx, query, args)
	if err != nil {
		cancel()
		c.done(ctx, query)
		return nil, err
	}
	// The rows are read under the deadline, and a statement that writes
	// (INSERT ... RETURNING) is done once they are closed.
	return &appRows{Rows: rows, end: func() {
		cancel()
		c.done(ctx, query)
	}}, nil
}

// Ping checks the connection under the statement deadline: the health
// check pings, and a Postgres that stopped answering must fail it, not
// hold it.
func (c *appConn) Ping(ctx context.Context) error {
	bctx, cancel := c.bound(ctx)
	defer cancel()
	return c.pgxConn.Ping(bctx)
}

// PrepareContext is refused: sqlc's code and the stores run statements
// directly, and a prepared statement would bypass the deadline and the
// write reports.
func (c *appConn) PrepareContext(context.Context, string) (driver.Stmt, error) {
	return nil, fmt.Errorf("db: prepared statements are not used on the app pools")
}

func (c *appConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *appConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	deadline := time.Now().Add(timeouts.tx)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	// pgx runs the COMMIT or ROLLBACK on the context BEGIN had, so the
	// whole transaction is under the deadline; it is released at the end.
	bctx, cancel := context.WithDeadline(ctx, deadline)
	tx, err := c.pgxConn.BeginTx(bctx, opts)
	if err != nil {
		cancel()
		return nil, err
	}
	c.tx = openTx{ctx: ctx, deadline: deadline}
	return &appTx{Tx: tx, conn: c, cancel: cancel}, nil
}

func (c *appConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

type appTx struct {
	driver.Tx
	conn   *appConn
	cancel context.CancelFunc
}

// Commit commits and then reports the transaction's writes, whether or
// not the COMMIT succeeded: after a failed one the reports only drop what
// was current, which costs reads, never a stale value.
func (t *appTx) Commit() error {
	defer t.end()
	err := t.Tx.Commit()
	t.conn.committed()
	return err
}

func (t *appTx) Rollback() error {
	defer t.end()
	return t.Tx.Rollback()
}

func (t *appTx) end() {
	t.conn.tx = openTx{}
	t.cancel()
}

type appRows struct {
	driver.Rows
	end func()
	// closed guards end: database/sql closes rows once, but be sure.
	closed bool
}

func (r *appRows) Close() error {
	err := r.Rows.Close()
	if !r.closed {
		r.closed = true
		r.end()
	}
	return err
}
