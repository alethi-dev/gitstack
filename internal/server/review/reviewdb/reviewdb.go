// Package reviewdb is the Postgres implementation of the review data store
// (docs/design/2026-10-20-review-data-in-postgres.md, Code shape): review
// records, op logs, stack descriptions, the review and push counters, land
// journals and CI requests, in the tables of migrations/. A record is a
// reviews row (the fields pages filter on as columns, the rest as JSON),
// its review_patchsets rows and its review_reviewers rows; each op log
// has its summary beside it (summary.go). It implements store.Backend for
// one repo at a time; store.Apply runs a unit of work as one transaction.
//
// Rules the queries keep:
//
//   - Every write locks the repo's review_repos row first, once per
//     transaction, before any other row. Units of work on one repo
//     therefore serialize, and nothing takes rows in another order
//     (review_repos, then review_branches, then reviews in ascending num).
//   - Record and description writes bump the repo's records_version and
//     take the new value as the row's version, spelled v<n>, so a version
//     is never handed out twice, even across a delete and a re-create. Op
//     appends bump nothing; a review's op version is its last op's seq,
//     which its summary row keeps.
//   - Nothing here runs git. Postgres is reached only from this package and
//     refstore (depguard rule storage-postgres), and this package never
//     touches a ref row.
//   - Every call has a deadline (limits.go): QueryTimeout for a read
//     outside a unit of work, ApplyTimeout for a whole unit, so a hung
//     Postgres refuses fast instead of holding the repo lock or a client's
//     push. A deadline that fires, or a database that cannot be reached,
//     is store.ErrUnavailable.
//   - Because every write takes the repo's review_repos row first, units
//     of work on one repo run one at a time: a comment append waits behind
//     any unit in flight on its repo, a land's record apply included. Rule
//     2 of the design (no git inside a transaction) keeps every unit short,
//     and that is what keeps the wait cheap.
package reviewdb

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

//go:embed migrations/*.sql
var migrations embed.FS

// MigrationTable is goose's version table for these migrations, apart from
// refstore's, so the two sets move on their own until the storage design's
// step 5 folds them into one baseline.
const MigrationTable = "reviewdb_goose_version"

// DB is the review data in one Postgres database, shared by every repo.
type DB struct {
	pool *pgxpool.Pool
	// queryTimeout bounds each read outside a unit of work, applyTimeout
	// each unit; QueryTimeout and ApplyTimeout unless a test shortens them.
	queryTimeout, applyTimeout time.Duration
}

// New serves the review data from pool. The caller owns the pool; run
// Migrate before the first read. Open is New for a URL, connected and
// migrated.
func New(pool *pgxpool.Pool) *DB {
	return &DB{pool: pool, queryTimeout: QueryTimeout, applyTimeout: ApplyTimeout}
}

// Migrate applies the pending migrations. Concurrent callers (servers
// starting together) serialize on a Postgres session lock. A database a
// newer GitStack migrated is refused with a *schemaver.NewerError, and
// nothing runs over it.
//
// The pool needs two connections at least: goose's lock holds one for the
// whole run while migration 00004 works on others.
func (db *DB) Migrate(ctx context.Context) error {
	if n := db.pool.Config().MaxConns; n < 2 {
		return fmt.Errorf("reviewdb: migrate: the pool allows %d connection; migrations need 2 (goose's lock holds one)", n)
	}
	sdb := stdlib.OpenDBFromPool(db.pool)
	defer sdb.Close()
	return migrate(ctx, sdb, goMigrations(db)...)
}

// goMigrations are the migrations written in Go, numbered among the SQL
// files in migrations/ (a new SQL migration takes the next number after
// both): 00004 fills the review summaries 00003 added, which SQL cannot
// fold (summary.go).
func goMigrations(db *DB) []*goose.Migration {
	return []*goose.Migration{
		goose.NewGoMigration(4, &goose.GoFunc{RunDB: db.rebuildSummaries}, nil),
	}
}

func migrate(ctx context.Context, db *sql.DB, gomigrations ...*goose.Migration) error {
	p, err := provider(db, gomigrations...)
	if err != nil {
		return err
	}
	if err := schemaver.Check(ctx, p, "the review data"); err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("reviewdb: migrate: %w", err)
	}
	return nil
}

// provider is goose's runner for the migrations, the SQL files and
// gomigrations, under a Postgres session lock.
func provider(db *sql.DB, gomigrations ...*goose.Migration) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("reviewdb: migration lock: %w", err)
	}
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, sub,
		goose.WithTableName(MigrationTable),
		goose.WithSessionLocker(locker),
		goose.WithDisableGlobalRegistry(true),
		goose.WithGoMigrations(gomigrations...),
	)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: migrations: %w", err)
	}
	return p, nil
}

// Backend returns the store.Backend for the repo whose ULID is repoID.
func (db *DB) Backend(repoID string) (store.Backend, error) {
	if repoID == "" {
		return nil, errors.New("reviewdb: repo has no id")
	}
	return backend{db: db, reader: reader{repo: repoID, q: limited{q: db.pool, timeout: db.queryTimeout}}}, nil
}

// querier is what reads and writes run on: the pool outside a unit of
// work, the unit's transaction inside one.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// reader is the read half for one repo.
type reader struct {
	repo string
	q    querier
}

var _ store.Reader = reader{}

// backend is one repo's store.Backend: reads on the pool, units of work in
// a transaction each.
type backend struct {
	reader
	db *DB
}

// Apply implements store.Backend: fn runs in one transaction, committed
// when fn returns nil and rolled back when it fails. The whole unit,
// commit included, has applyTimeout, or the deadline the caller asked for
// with store.WithUnitTimeout; every statement fn makes runs under that
// deadline, whatever context fn passes it.
//
// BEGIN goes out with fn's first statement, in one round trip, and
// COMMIT with the writes fn left waiting (unit.go); a unit that sends no
// statement sends nothing at all. The lock a write takes goes out with
// that write (writer.lock).
//
// A deadline that fires before the unit has a connection is
// store.ErrUnavailable, as any outage is; one that fires once it sent its
// BEGIN (with its first statement, a lock wait there included) is the
// unit running too long, store.ErrUnitDeadline (which is ErrUnavailable
// too).
func (b backend) Apply(ctx context.Context, fn func(w store.Writer) error) error {
	timeout := b.db.applyTimeout
	if d, ok := store.UnitTimeout(ctx); ok {
		timeout = d
	}
	unit, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := unit.Deadline()
	began, err := runUnit(unit, b.db.pool, func(u *unitConn) error {
		return fn(&writer{reader: reader{repo: b.repo, q: limited{q: u, deadline: deadline}}, unit: u})
	})
	// The deadline, not unit.Err(): a statement's own context (limited)
	// carries the same deadline on its own timer, which can fire and end
	// the statement a moment before unit's timer marks unit done.
	if err != nil && began && ctx.Err() == nil && !time.Now().Before(deadline) {
		return &unitDeadlineError{timeout: timeout, err: err}
	}
	return transient(err)
}

// unitDeadlineError is a unit of work that ran past its deadline.
type unitDeadlineError struct {
	timeout time.Duration
	err     error
}

func (e *unitDeadlineError) Error() string {
	return fmt.Sprintf("the review data write ran past its %s deadline: %v", e.timeout, e.err)
}

func (e *unitDeadlineError) Unwrap() []error {
	return []error{store.ErrUnitDeadline, store.ErrUnavailable, e.err}
}

// writer is the write half inside one transaction.
type writer struct {
	reader
	// unit is the transaction's connection, for the writes that wait to
	// go out with the next statement (later).
	unit *unitConn
	// locked: the lock of the repo's row is sent, or waits to go out
	// with the next statement.
	locked bool
}

var _ store.Writer = (*writer)(nil)

// lock takes the repo's review_repos row, creating it on the repo's first
// write, once per transaction. Every write calls it before touching any
// other row (the lock order in the package comment). The lock waits to go
// out with the write that follows it, in the same round trip, and runs
// before it; a read after it runs after it too, under the lock.
//
// It is one statement: ON CONFLICT DO UPDATE locks the existing row in
// the strength its SET needs, FOR UPDATE's here (the SET names the key
// column), as the SELECT ... FOR UPDATE it replaced took it, and WHERE
// false leaves the row as it is. A row it creates sets cut_over, a column
// left from the move to Postgres that nothing reads, as every other row
// has it.
func (w *writer) lock() {
	if w.locked {
		return
	}
	w.later(`INSERT INTO review_repos (repo_id, cut_over, cut_over_at) VALUES ($1, true, now())
		 ON CONFLICT (repo_id) DO UPDATE SET repo_id = excluded.repo_id WHERE false`,
		func(err error) error { return fmt.Errorf("reviewdb: lock repo: %w", err) }, w.repo)
	w.locked = true
}

// later queues a write whose answer nothing waits for, to go out with the
// unit's next statement or its COMMIT (unitConn.later). Its error, wrapped
// by wrap, fails that statement, or the unit's commit; the unit then
// rolls back as for any failed write.
func (w *writer) later(sql string, wrap func(error) error, args ...any) {
	w.unit.later(sql, wrap, args...)
}

// Flush implements store.Writer: the writes waiting with later go out now,
// under the unit's deadline.
func (w *writer) Flush(ctx context.Context) error {
	q, ok := w.q.(limited)
	if !ok {
		return w.unit.flush(ctx)
	}
	ctx, cancel := q.bound(ctx)
	defer cancel()
	return transient(w.unit.flush(ctx))
}

// nextVersion locks the repo and bumps its records_version, returning the
// new value: the version of the description about to be written, or of a
// record deleted. A record save bumps it in its own statement
// (bumpVersion).
func (w *writer) nextVersion(ctx context.Context) (int64, error) {
	w.lock()
	var v int64
	err := w.q.QueryRow(ctx,
		`UPDATE review_repos SET records_version = records_version + 1 WHERE repo_id = $1 RETURNING records_version`,
		w.repo).Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("reviewdb: bump records version: %w", err)
	}
	return v, nil
}

// version spells a row version as the store hands it out.
func version(n int64) string {
	return "v" + strconv.FormatInt(n, 10)
}

// parseVersion reads a version the store handed out; ok is false for
// anything else, a git blob id included.
func parseVersion(s string) (int64, bool) {
	digits, found := strings.CutPrefix(s, "v")
	if !found {
		return 0, false
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != digits {
		return 0, false
	}
	return n, true
}

// errNoSuchReview marks a well-formed review id that no row can have: one
// with leading zeros (R07) or past the integer range. Reads treat it as
// absent; writes refuse it.
var errNoSuchReview = errors.New("reviewdb: no review can have this id")

// reviewNum is the num column of reviewID. A malformed id is an error, as
// git's ref constructors make it; errNoSuchReview for an id no row holds.
func reviewNum(reviewID string) (int32, error) {
	if !reviewid.Valid(reviewID) {
		return 0, fmt.Errorf("invalid review_id %q", reviewID)
	}
	n, err := strconv.ParseInt(reviewID[1:], 10, 32)
	if err != nil || n <= 0 || "R"+strconv.FormatInt(n, 10) != reviewID {
		return 0, fmt.Errorf("%w: %q", errNoSuchReview, reviewID)
	}
	return int32(n), nil
}

// reviewNums is reviewNum over ids, leaving out every id no row can have.
func reviewNums(ids []string) []int32 {
	nums := make([]int32, 0, len(ids))
	for _, id := range ids {
		if n, err := reviewNum(id); err == nil {
			nums = append(nums, n)
		}
	}
	return nums
}

// reviewID is the R<n> id of a num column.
func reviewID(num int32) string {
	return "R" + strconv.FormatInt(int64(num), 10)
}
