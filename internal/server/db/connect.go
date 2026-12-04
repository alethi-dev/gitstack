// Package db owns the server's app database on Postgres: connection setup,
// goose migrations, and the sqlc-generated query layer
// (docs/design/2026-10-30-app-tables-to-postgres.md).
//
// The app tables live in the Postgres database GITSTACK_DATABASE_URL names,
// beside the review data and the storage tables, under migrations of their
// own (app_goose_version). The server holds two pools on it: "app" for
// writes and "app-read", whose transactions are read only.
package db

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/alethi-dev/gitstack/internal/server/db/migrations"
	"github.com/alethi-dev/gitstack/internal/storage/pgtrace"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// Deadlines, as review data's (reviewdb's limits.go): a Postgres that
// hangs must refuse a request rather than hold it.
const (
	// QueryTimeout bounds each statement run outside a transaction, rows
	// read included.
	QueryTimeout = 2 * time.Second
	// TxTimeout bounds each transaction, from BEGIN to COMMIT.
	TxTimeout = 5 * time.Second
	// connectTimeout bounds each new connection a pool dials.
	connectTimeout = 2 * time.Second
	// migrateTimeout bounds Prepare's migrations, which wait on goose's
	// session lock while another server migrates.
	migrateTimeout = 5 * time.Minute
)

// The pools' names: the db.pool tag on each statement's span.
const (
	PoolApp     = "app"
	PoolAppRead = "app-read"
)

// defaultMaxConns caps each pool's connections. With review data's pool
// and refstore's, a server stays far under Postgres's default 100.
const defaultMaxConns = 10

// MigrationTable is goose's version table for the app tables, apart from
// review data's and refstore's.
const MigrationTable = "app_goose_version"

// migrationLockID is the app migrations' Postgres advisory lock, apart
// from the other migration sets' so they never wait on each other.
const migrationLockID = 0x617070646200 // "appdb"

// Options shape a pool.
type Options struct {
	// Read makes the read pool: every transaction on it is read only
	// (default_transaction_read_only), so a write through it fails
	// loudly instead of landing on the wrong pool.
	Read bool
	// MaxConns caps the pool's connections; 0 is 10. Tests open many
	// databases and keep theirs small.
	MaxConns int32
	// AppName is the connections' application_name, which names them in
	// pg_stat_activity; "" is AppNameServer.
	AppName string
}

// The application names the app database's connections carry.
const (
	// AppNameServer is a serving server's pools.
	AppNameServer = "gitstack-server"
	// AppNameListener is a serving server's live-update listener
	// (appdb.ListenEntityCache), one session a server, so the usage ping
	// counts the servers running on a database by it.
	AppNameListener = "gitstack-server-listener"
	// AppNameCLI is the gitstack-server subcommands' that use the database
	// once and exit (dev, reviews).
	AppNameCLI = "gitstack-server-cli"
)

// Connect returns a pool on the Postgres database at url without
// connecting: pgx dials on first use. The server connects at once and
// readies the database behind its ready gate (Prepare), so it starts
// whatever Postgres is doing.
//
// Every statement on the pool is traced and counted (pgtrace, named
// "pg.<Name>" from sqlc's "-- name:" line), clears the request's memo of
// app lookups when it writes (memoclear.go), is reported to the pool's
// write watchers (WatchWrites), and runs under a deadline: QueryTimeout
// outside a transaction, the transaction's TxTimeout inside one. Closing
// the returned *sql.DB closes the pool.
func Connect(url string, o Options) (*sql.DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx's parse errors leave the password out.
		return nil, fmt.Errorf("app database URL: %w", err)
	}
	if cfg.ConnConfig.ConnectTimeout == 0 || cfg.ConnConfig.ConnectTimeout > connectTimeout {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = cmp.Or(o.AppName, AppNameServer)
	name := PoolApp
	if o.Read {
		name = PoolAppRead
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	cfg.ConnConfig.Tracer = pgtrace.Tracer{Pool: name}
	cfg.MaxConns = o.MaxConns
	if cfg.MaxConns <= 0 {
		cfg.MaxConns = defaultMaxConns
	}
	cfg.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("app database pool: %w", err)
	}
	sqlDB := sql.OpenDB(newConnector(pool))
	// pgx's pool caps the connections, not database/sql: a statement then
	// waits for one inside connector.Connect, under its deadline, where
	// database/sql's own queue would wait as long as the caller's context.
	// database/sql hands each connection back to pgx's pool when it is
	// done, as stdlib.OpenDBFromPool does: pgx's pool keeps the idle ones
	// healthy, and its counts see every use.
	sqlDB.SetMaxOpenConns(0)
	sqlDB.SetMaxIdleConns(0)
	return sqlDB, nil
}

// Prepare readies the database behind the write pool: it checks that
// Postgres answers and runs the pending migrations. It is safe to run
// again after it failed, and on several servers at once (they serialize
// on a session lock).
func Prepare(ctx context.Context, sqlDB *sql.DB) error {
	pctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	err := sqlDB.PingContext(pctx)
	cancel()
	if err != nil {
		return fmt.Errorf("reach the app database: %w", err)
	}
	mctx, cancel := context.WithTimeout(ctx, migrateTimeout)
	defer cancel()
	return Migrate(mctx, sqlDB)
}

// Open connects to the database at url and readies it (Connect, then
// Prepare for the write pool, or a ping for a read pool), for the
// commands that use the database once and exit.
func Open(ctx context.Context, url string, o Options) (*sql.DB, error) {
	sqlDB, err := Connect(url, o)
	if err != nil {
		return nil, err
	}
	if o.Read {
		pctx, cancel := context.WithTimeout(ctx, QueryTimeout)
		err = sqlDB.PingContext(pctx)
		cancel()
		if err != nil {
			err = fmt.Errorf("reach the app database: %w", err)
		}
	} else {
		err = Prepare(ctx, sqlDB)
	}
	if err != nil {
		sqlDB.Close()
		return nil, err
	}
	return sqlDB, nil
}

// Migrate applies the app tables' pending migrations through goose's
// provider: its own version table, a session lock and no global registry,
// so the three migration sets on the database (the app's, review data's,
// refstore's) share nothing. The pool needs two connections: the lock
// holds one.
//
// A database whose schema is newer than every migration this binary knows
// was last run by a newer GitStack: Migrate refuses it with a
// *schemaver.NewerError and changes nothing (migrations only go forward).
func Migrate(ctx context.Context, sqlDB *sql.DB) error {
	p, err := provider(sqlDB)
	if err != nil {
		return err
	}
	if err := schemaver.Check(ctx, p, "the app database"); err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrate the app database: %w", err)
	}
	return nil
}

// provider is goose's runner for the app migrations.
func provider(sqlDB *sql.DB) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(migrationLockID))
	if err != nil {
		return nil, fmt.Errorf("app migration lock: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS,
		goose.WithTableName(MigrationTable),
		goose.WithSessionLocker(locker),
		goose.WithDisableGlobalRegistry(true),
	)
	if err != nil {
		return nil, fmt.Errorf("app migrations: %w", err)
	}
	return p, nil
}

// Describe names the database at url for an operator, as host/name, with
// no user or password; "" when url does not parse.
func Describe(url string) string {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil || url == "" {
		return ""
	}
	cc := cfg.ConnConfig
	return fmt.Sprintf("postgres %s:%d/%s", cc.Host, cc.Port, cc.Database)
}
