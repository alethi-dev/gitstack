// Package refstore keeps every repo's refs, version, pack list and write
// lease in Postgres: the "refs in Postgres" half of
// docs/design/2026-10-17-cloud-storage.md.
//
// Commit is the one commit point (rule 3): every ref change goes through
// it, as a compare-and-swap (rule 4) fenced by the repo's write lease
// (rule 5), in one transaction that also records the pack files the
// change's objects were uploaded in (rule 2: the caller uploads first).
// Nothing outside this package touches the four tables; the depguard rule
// in .golangci.yml keeps the Postgres driver here, and
// TestOnlyCommitWritesRefRows keeps ref-row writes inside Commit.
package refstore

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/alethi-dev/gitstack/internal/storage/pgtrace"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// URLEnv names the Postgres the server's storage core connects to.
const URLEnv = "GITSTACK_DATABASE_URL"

//go:embed migrations/*.sql
var migrations embed.FS

// MigrationTable is goose's version table for these migrations. It is not
// goose's default name, so the app's own tables, in the same database,
// keep migrations of their own.
const MigrationTable = "refstore_goose_version"

var (
	// ErrRepoNotFound is returned for a repo with no repo_state row.
	ErrRepoNotFound = errors.New("refstore: repo not found")
	// ErrRepoExists is returned by CreateRepo for a repo that has a row.
	ErrRepoExists = errors.New("refstore: repo already exists")
	// ErrRepoDeleted is returned for reads and writes of a deleted repo.
	ErrRepoDeleted = errors.New("refstore: repo is deleted")
	// ErrLeaseLost is returned by a fenced write, a renewal or a release
	// when the caller's lease is no longer the repo's current one: another
	// server took it, or it expired.
	ErrLeaseLost = errors.New("refstore: write lease lost")
	// ErrLeaseHeld is returned by AcquireLease while another holder's
	// lease is live.
	ErrLeaseHeld = errors.New("refstore: write lease held")
	// ErrRefMoved is returned by Commit when a ref no longer holds the old
	// value the update expected. A RefMovedError carries the details.
	ErrRefMoved = errors.New("refstore: ref moved")
)

// RefMovedError is Commit's compare-and-swap refusal for one ref.
type RefMovedError struct {
	Name string
	// Old is the value the update expected; "" is "absent".
	Old string
}

func (e *RefMovedError) Error() string {
	old := e.Old
	if old == "" {
		old = "absent"
	}
	return fmt.Sprintf("refstore: ref %s no longer at %s", e.Name, old)
}

func (e *RefMovedError) Is(target error) bool { return target == ErrRefMoved }

// Store is the Postgres-backed ref store.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to the Postgres at url, runs the migrations, and returns
// the store. Close releases the pool. A database a newer GitStack
// migrated is refused with a *schemaver.NewerError; OpenWith chooses.
func Open(ctx context.Context, url string) (*Store, error) {
	return OpenWith(ctx, url, schemaver.Refuse)
}

// OpenWith is Open with onNewer deciding what a schema newer than this
// binary's does: the server passes schemaver.ForServer, which serves it
// with a warning on the hosted service.
func OpenWith(ctx context.Context, url string, onNewer schemaver.OnNewer) (*Store, error) {
	pool, err := newPool(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("refstore: connect: %w", err)
	}
	s := &Store{pool: pool}
	if err := onNewer.Allow(s.Migrate(ctx)); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// newPool connects a pool to url whose queries are traced and counted
// in the request's totals (pgtrace), as the review data's and the app
// tables' are: under the storage core a request's syncs, leases and
// commits are Postgres round trips the request waits on.
func newPool(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = pgtrace.Tracer{Pool: "refs"}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// Close closes the connection pool.
func (s *Store) Close() { s.pool.Close() }

// Migrate applies the pending migrations. Concurrent callers (servers
// starting together) serialize on a Postgres session lock. A database a
// newer GitStack migrated is refused with a *schemaver.NewerError, and
// nothing runs over it.
func (s *Store) Migrate(ctx context.Context) error {
	db := stdlib.OpenDBFromPool(s.pool)
	defer db.Close()
	return migrate(ctx, db)
}

func migrate(ctx context.Context, db *sql.DB) error {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("refstore: migration lock: %w", err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"),
		goose.WithTableName(MigrationTable),
		goose.WithSessionLocker(locker),
		goose.WithDisableGlobalRegistry(true),
	)
	if err != nil {
		return fmt.Errorf("refstore: migrations: %w", err)
	}
	if err := schemaver.Check(ctx, p, "the ref store"); err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("refstore: migrate: %w", err)
	}
	return nil
}

func mustSub(f embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// State is a repo's repo_state row, lease aside.
type State struct {
	RepoID           string
	Version          int64
	DefaultBranch    string
	TombstoneHorizon int64
	Deleted          bool
	// PendingPushes is set while the repo has a pending-push row: a push
	// whose post-receive work is not done (repocache replays it).
	PendingPushes bool
}

// CreateRepo adds a repo at version 0 with no refs. Its initial refs then
// go through Commit like any other change. An id the purge removed is
// refused (ErrRepoPurged): its leftover files, if any, are the sweep's to
// delete, and a new repo must never inherit them.
//
// The check follows the insert, in one transaction: an insert that raced
// a purge of the same id waits for the purge to commit, then succeeds on
// the freed key, and only a read after it sees the purge's record.
func (s *Store) CreateRepo(ctx context.Context, repoID, defaultBranch string) error {
	return s.createRepo(ctx, repoID, defaultBranch, nil)
}

// createRepo is CreateRepo, with the row's purge_after set keep from now
// when keep is given (CreateStaged).
func (s *Store) createRepo(ctx context.Context, repoID, defaultBranch string, keep *float64) error {
	if err := validBranch(defaultBranch); err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("refstore: create %s: %w", repoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	_, err = tx.Exec(ctx,
		`INSERT INTO repo_state (repo_id, version, default_branch, tombstone_horizon, lease_epoch, purge_after)
		 VALUES ($1, 0, $2, 0, 0, now() + make_interval(secs => $3))`, repoID, defaultBranch, keep)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("%w: %s", ErrRepoExists, repoID)
	}
	if err != nil {
		return fmt.Errorf("refstore: create %s: %w", repoID, err)
	}
	var purged bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repo_purged WHERE repo_id = $1)`, repoID).Scan(&purged); err != nil {
		return fmt.Errorf("refstore: create %s: %w", repoID, err)
	}
	if purged {
		return fmt.Errorf("%w: %s", ErrRepoPurged, repoID)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("refstore: create %s: %w", repoID, err)
	}
	return nil
}

// State reads a repo's row: the one indexed read a warm cache's sync costs.
func (s *Store) State(ctx context.Context, repoID string) (State, error) {
	return readState(ctx, s.pool, repoID)
}

// States is State for many repos in one read: each repo's state by its
// id. A repo the truth has no row for is left out; a deleted one is in,
// with Deleted set. A page that reads many repos checks their caches
// with it (repocache's Prime).
func (s *Store) States(ctx context.Context, repoIDs []string) (map[string]State, error) {
	out := make(map[string]State, len(repoIDs))
	if len(repoIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT s.repo_id, s.version, s.default_branch, s.tombstone_horizon, s.deleted_at IS NOT NULL,
		        EXISTS (SELECT 1 FROM repo_push_pending p WHERE p.repo_id = s.repo_id)
		 FROM repo_state s WHERE s.repo_id = ANY($1)`, repoIDs)
	if err != nil {
		return nil, fmt.Errorf("refstore: states of %d repos: %w", len(repoIDs), err)
	}
	defer rows.Close()
	for rows.Next() {
		var st State
		if err := rows.Scan(&st.RepoID, &st.Version, &st.DefaultBranch, &st.TombstoneHorizon, &st.Deleted, &st.PendingPushes); err != nil {
			return nil, fmt.Errorf("refstore: states of %d repos: %w", len(repoIDs), err)
		}
		out[st.RepoID] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("refstore: states of %d repos: %w", len(repoIDs), err)
	}
	return out, nil
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func readState(ctx context.Context, q querier, repoID string) (State, error) {
	st := State{RepoID: repoID}
	err := q.QueryRow(ctx,
		`SELECT version, default_branch, tombstone_horizon, deleted_at IS NOT NULL,
		        EXISTS (SELECT 1 FROM repo_push_pending p WHERE p.repo_id = $1)
		 FROM repo_state WHERE repo_id = $1`, repoID).
		Scan(&st.Version, &st.DefaultBranch, &st.TombstoneHorizon, &st.Deleted, &st.PendingPushes)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	if err != nil {
		return State{}, fmt.Errorf("refstore: state of %s: %w", repoID, err)
	}
	return st, nil
}

// LiveBytes is PackBytes for a repo that is kept and live, in one read
// with its state: ErrRepoNotFound when the truth has no row for it, and
// ErrRepoDeleted when it is deleted. A write's size report reads it.
func (s *Store) LiveBytes(ctx context.Context, repoID string) (int64, error) {
	var (
		deleted bool
		n       int64
	)
	err := s.pool.QueryRow(ctx,
		`SELECT s.deleted_at IS NOT NULL,
		        (SELECT coalesce(sum(p.bytes), 0) FROM repo_packs p WHERE p.repo_id = s.repo_id AND p.replaced_by IS NULL)
		 FROM repo_state s WHERE s.repo_id = $1`, repoID).Scan(&deleted, &n)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	case err != nil:
		return 0, fmt.Errorf("refstore: live bytes of %s: %w", repoID, err)
	case deleted:
		return 0, fmt.Errorf("%w: %s", ErrRepoDeleted, repoID)
	}
	return n, nil
}

// SetDefaultBranch points the repo's HEAD at branch. It bumps the version,
// so every cache resets HEAD on its next sync. It needs the write lease.
func (s *Store) SetDefaultBranch(ctx context.Context, l Lease, branch string) (int64, error) {
	if err := validBranch(branch); err != nil {
		return 0, err
	}
	var v int64
	err := s.pool.QueryRow(ctx,
		`UPDATE repo_state SET default_branch = $4, version = version + 1
		 WHERE repo_id = $1 AND lease_holder = $2 AND lease_epoch = $3
		   AND lease_expires > clock_timestamp() AND deleted_at IS NULL
		 RETURNING version`, l.RepoID, l.Holder, l.Epoch, branch).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := s.whyNot(ctx, l.RepoID, ErrLeaseLost); !errors.Is(err, ErrLeaseLost) {
			return 0, err
		}
		return 0, s.whyLost(ctx, l)
	}
	if err != nil {
		return 0, fmt.Errorf("refstore: set default branch of %s: %w", l.RepoID, err)
	}
	return v, nil
}

// MarkDeleted sets deleted_at: reads and writes refuse from then on, and
// Restore undoes it. Rows and packs stay until the purge.
func (s *Store) MarkDeleted(ctx context.Context, repoID string) error {
	return s.setDeleted(ctx, repoID, true)
}

// Restore clears deleted_at.
func (s *Store) Restore(ctx context.Context, repoID string) error {
	return s.setDeleted(ctx, repoID, false)
}

// setDeleted sets or clears deleted_at. A delete mark keeps its first
// time, which the purge's age counts from.
func (s *Store) setDeleted(ctx context.Context, repoID string, deleted bool) error {
	q := `UPDATE repo_state SET deleted_at = NULL WHERE repo_id = $1`
	if deleted {
		q = `UPDATE repo_state SET deleted_at = coalesce(deleted_at, now()) WHERE repo_id = $1`
	}
	tag, err := s.pool.Exec(ctx, q, repoID)
	if err != nil {
		return fmt.Errorf("refstore: delete flag of %s: %w", repoID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	return nil
}

// StoredTargets returns every object a live ref row points at: what the
// commit step's whyMissing probes with cat-file, after a failed upload, to
// tell an object the truth holds but the cache lacks from one a new
// target reaches.
func (s *Store) StoredTargets(ctx context.Context, repoID string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT target FROM repo_refs WHERE repo_id = $1 AND target IS NOT NULL ORDER BY target`, repoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: stored targets of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: stored targets of %s: %w", repoID, err)
	}
	return out, nil
}

// RefTargets returns the live targets of the named refs of repoID: a
// name with no row, or a deleted one (a tombstone), is left out. It is
// the compare-and-swap's read without its row lock, for a check before a
// write (pre-receive's) that the commit step's own compare-and-swap
// still guards.
func (s *Store) RefTargets(ctx context.Context, repoID string, names []string) (map[string]string, error) {
	out := map[string]string{}
	if len(names) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT name, target FROM repo_refs WHERE repo_id = $1 AND name = ANY($2) AND target IS NOT NULL`, repoID, names)
	if err != nil {
		return nil, fmt.Errorf("refstore: ref targets of %s: %w", repoID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, target string
		if err := rows.Scan(&name, &target); err != nil {
			return nil, fmt.Errorf("refstore: ref targets of %s: %w", repoID, err)
		}
		out[name] = target
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("refstore: ref targets of %s: %w", repoID, err)
	}
	return out, nil
}

// whyNot explains a fenced write that matched no row: the repo is gone or
// deleted, or else the lease is not the caller's (fallback).
func (s *Store) whyNot(ctx context.Context, repoID string, fallback error) error {
	st, err := s.State(ctx, repoID)
	switch {
	case err != nil:
		return err
	case st.Deleted:
		return fmt.Errorf("%w: %s", ErrRepoDeleted, repoID)
	default:
		return fmt.Errorf("%w: %s", fallback, repoID)
	}
}

var (
	oidRe    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	branchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// ValidOID reports whether s is a lowercase hex object id.
func ValidOID(s string) bool { return oidRe.MatchString(s) }

func validBranch(b string) error {
	if !branchRe.MatchString(b) || strings.HasPrefix(b, "refs/") || strings.Contains(b, "..") ||
		strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") {
		return fmt.Errorf("refstore: bad default branch %q", b)
	}
	return nil
}

// nullable maps "" to SQL NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// leaseTTLArg is a TTL as fractional seconds, for make_interval.
func leaseTTLArg(d time.Duration) float64 { return d.Seconds() }
