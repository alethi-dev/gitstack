package reviewdb

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtrace"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// migrateTimeout bounds Open's migrations, which wait on goose's session
// lock while another server migrates, and 00004 folds every op log.
const migrateTimeout = 5 * time.Minute

// Open connects to the Postgres at url, checks that it answers, runs the
// migrations, and returns the DB. Each connection the pool dials later is
// bounded by connectTimeout. Close releases the pool. A database a newer
// GitStack migrated is refused with a *schemaver.NewerError; OpenWith
// chooses.
func Open(ctx context.Context, url string) (*DB, error) {
	return OpenWith(ctx, url, schemaver.Refuse)
}

// OpenWith is Open with onNewer deciding what a schema newer than this
// binary's does: the server passes schemaver.ForServer, which serves it
// with a warning on the hosted service.
func OpenWith(ctx context.Context, url string, onNewer schemaver.OnNewer) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx's parse errors leave the password out.
		return nil, fmt.Errorf("reviewdb: database URL: %w", err)
	}
	if cfg.ConnConfig.ConnectTimeout == 0 || cfg.ConnConfig.ConnectTimeout > connectTimeout {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	cfg.ConnConfig.Tracer = pgtrace.Tracer{Pool: "reviews"}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: connect: %w", err)
	}
	db := New(pool)
	pctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	err = pool.Ping(pctx)
	cancel()
	if err != nil {
		pool.Close()
		return nil, transient(fmt.Errorf("reviewdb: connect: %w", err))
	}
	mctx, cancel := context.WithTimeout(ctx, migrateTimeout)
	err = onNewer.Allow(db.Migrate(mctx))
	cancel()
	if err != nil {
		pool.Close()
		return nil, transient(err)
	}
	return db, nil
}

// Close closes the connection pool.
func (db *DB) Close() { db.pool.Close() }

// Conn is the server's link to the review database. Connect makes one
// without ever failing: the server always starts, whatever Postgres is
// doing (design, When Postgres is down). Until the database has answered
// and migrated once, every repo is refused with store.ErrUnavailable;
// after that the pool reconnects on its own, one connection at a time, and
// each call's deadline turns an outage into store.ErrUnavailable.
type Conn struct {
	mu     sync.Mutex
	db     *DB
	err    error // why there is no db yet
	closed bool

	// key names a repo's rows: its ID, or what a test's Conn keys them by.
	key func(store.Repo) (string, error)
}

// Ready is a Conn over a database already open, for tests that wire
// review data the way the server does (reviewdbtest). Closing db is the
// caller's.
func Ready(db *DB) *Conn {
	return &Conn{db: db}
}

// ReadyKeyed is Ready with the repos' rows keyed by key rather than by
// their ID, for tests whose repos reuse IDs in fresh directories
// (reviewdbtest keys them by the ID and the bare path).
func ReadyKeyed(db *DB, key func(store.Repo) (string, error)) *Conn {
	return &Conn{db: db, key: key}
}

// keyOf is the key repo's rows have.
func (c *Conn) keyOf(repo store.Repo) (string, error) {
	if repo.ID == "" {
		return "", fmt.Errorf("%w: the repo has no id, which keys its review data", store.ErrUnavailable)
	}
	if c.key != nil {
		return c.key(repo)
	}
	return repo.ID, nil
}

// retryTiming paces Connect: how long the first attempt may hold up the
// server's start (it goes on in the background after that), and the
// background retries' backoff.
type retryTiming struct {
	first, min, max time.Duration
}

var defaultRetry = retryTiming{first: 3 * time.Second, min: time.Second, max: 30 * time.Second}

// Connect makes the server's link to the review database at url. It tries
// once, for up to a few seconds, so a server whose Postgres is up serves
// review data from its first request; when that fails it keeps trying in
// the background, backing off to every 30 seconds, and the server starts
// meanwhile. The pool closes when ctx ends. onNewer decides what a
// database a newer GitStack migrated does (OpenWith); refused, it is not
// retried, and every repo's review data is refused with the reason.
func Connect(ctx context.Context, url string, onNewer schemaver.OnNewer) *Conn {
	return connect(ctx, url, onNewer, defaultRetry)
}

func connect(ctx context.Context, url string, onNewer schemaver.OnNewer, t retryTiming) *Conn {
	c := &Conn{err: errors.New("connecting")}
	context.AfterFunc(ctx, c.close)
	// The first attempt holds up the start for t.first at most, but is not
	// cut off by it: its migrations run to their own deadline
	// (migrateTimeout), and the background retries start only once it has
	// failed.
	done := make(chan bool, 1)
	go func() { done <- c.attempt(ctx, url, onNewer) }()
	select {
	case ok := <-done:
		if !ok {
			go c.retry(ctx, url, onNewer, t)
		}
	case <-time.After(t.first):
		go func() {
			if !<-done {
				c.retry(ctx, url, onNewer, t)
			}
		}()
	}
	return c
}

// retry tries again with a backoff until an attempt succeeds or ctx ends.
func (c *Conn) retry(ctx context.Context, url string, onNewer schemaver.OnNewer, t retryTiming) {
	wait := t.min
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if c.attempt(ctx, url, onNewer) {
			return
		}
		wait = min(wait*2, t.max)
	}
}

// attempt opens the database once; true when the Conn is done connecting
// (connected, refused a schema a newer GitStack migrated, or closed
// meanwhile).
func (c *Conn) attempt(ctx context.Context, url string, onNewer schemaver.OnNewer) bool {
	db, err := OpenWith(ctx, url, onNewer)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		if db != nil {
			db.Close()
		}
		return true
	}
	// Trying again cannot help a newer schema: it stays refused until the
	// server runs that release again or its backup is restored.
	var newer *schemaver.NewerError
	if errors.As(err, &newer) {
		c.err = err
		log.Error("review data: refused on every repo", "err", err)
		return true
	}
	if err != nil {
		c.err = err
		log.Warn("review data: cannot reach Postgres; review data on repos that need it is refused until it answers", "err", err)
		return false
	}
	c.db, c.err = db, nil
	log.Info("review data: connected to Postgres")
	return true
}

func (c *Conn) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.db != nil {
		c.db.Close()
	}
}

// DB is the connected database, or store.ErrUnavailable (wrapping why)
// while Connect has not reached it.
func (c *Conn) DB() (*DB, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, fmt.Errorf("%w: the review database is closed", store.ErrUnavailable)
	}
	if c.db == nil {
		return nil, fmt.Errorf("%w: %w", store.ErrUnavailable, c.err)
	}
	return c.db, nil
}

// Choose is the server's store.Chooser: every repo's review data is
// served from Postgres (docs/design/2026-10-20-review-data-in-postgres.md).
// While Postgres has not answered since start, every repo is refused with
// store.ErrUnavailable; after that an outage fails each read and write
// with it. A repo with no ID is refused: its ID keys its rows.
func (c *Conn) Choose(_ context.Context, repo store.Repo) (store.Backend, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.Backend(key)
}

var _ store.RepoAdmin = (*Conn)(nil)

// State implements store.RepoAdmin.
func (c *Conn) State(ctx context.Context, repo store.Repo) (store.RepoState, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return store.RepoState{}, err
	}
	return db.repoState(ctx, key)
}

// DeleteRepo implements store.RepoAdmin.
func (c *Conn) DeleteRepo(ctx context.Context, repo store.Repo) error {
	key, db, err := c.keyed(repo)
	if err != nil {
		return err
	}
	return db.deleteRepo(ctx, key)
}

// RaiseCounters implements store.RepoAdmin.
func (c *Conn) RaiseCounters(ctx context.Context, repo store.Repo, review, push int) error {
	key, db, err := c.keyed(repo)
	if err != nil {
		return err
	}
	return db.raiseCounters(ctx, key, review, push)
}

// RenameRecords implements store.RepoAdmin.
func (c *Conn) RenameRecords(ctx context.Context, repo store.Repo, qual string) (int, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return 0, err
	}
	return db.renameRecords(ctx, key, qual)
}

// RecordsVersions implements store.RepoAdmin: one query over the repos'
// review_repos rows, v0 for a repo with none. A Conn that keys rows for
// tests (ReadyKeyed) leads each token with the repo's key, as the tests'
// backends lead RecordsVersion (reviewdbtest), so a repo id the tests
// reuse never matches another test's token.
func (c *Conn) RecordsVersions(ctx context.Context, repos []store.Repo) ([]string, error) {
	keys := make([]string, len(repos))
	for i, repo := range repos {
		key, err := c.keyOf(repo)
		if err != nil {
			return nil, err
		}
		keys[i] = key
	}
	db, err := c.DB()
	if err != nil {
		return nil, err
	}
	versions, err := db.recordsVersions(ctx, keys)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = version(versions[key])
		if c.key != nil {
			out[i] = key + ":" + out[i]
		}
	}
	return out, nil
}

// CheckSummaries is DB.CheckSummaries on the connected database.
func (c *Conn) CheckSummaries(ctx context.Context, fix bool) (store.SummaryCheck, error) {
	db, err := c.DB()
	if err != nil {
		return store.SummaryCheck{}, err
	}
	return db.CheckSummaries(ctx, fix)
}

// keyed is repo's key and the connected database.
func (c *Conn) keyed(repo store.Repo) (string, *DB, error) {
	key, err := c.keyOf(repo)
	if err != nil {
		return "", nil, err
	}
	db, err := c.DB()
	if err != nil {
		return "", nil, err
	}
	return key, db, nil
}
