package refstore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each repo's record for the operator's view: its repo_state row and its
// checks. repo_shadow keeps the last failed integrity check of each repo
// (the check_* columns). The table is named for the shadow copy, whose
// own columns migration 00019 dropped; its copied_version column is no
// longer written.

// RepoRecord is one repo as the operator's view sees it: its repo_state
// row and its last checks.
type RepoRecord struct {
	// RepoID is the id of the repo_state row: a store's.
	RepoID string
	// Repo is the repo the store holds the data of; "" for a store a
	// history rewrite replaced, or one staged for a rewrite of a repo
	// that already moved once.
	Repo string
	// Stored is true when the repo has a repo_state row.
	Stored  bool
	Version int64
	Deleted bool
	// DeletedAt is when the repo was marked deleted; zero when it is not.
	DeletedAt time.Time
	// PurgeAfter is the store's own purge date, which replaces the general
	// age; zero when it has none. PurgeHeld is set while a rewrite holds
	// the store from the purge with no date yet.
	PurgeAfter time.Time
	PurgeHeld  bool
	// Refs is the number of live ref rows.
	Refs int

	// CheckKind, CheckError and CheckFailedAt are the last failed
	// integrity check ("connectivity" or "full").
	CheckKind     string
	CheckError    string
	CheckFailedAt time.Time
	// PassedAt is the last passing check of either speed; FullAt the last
	// passing full check.
	PassedAt time.Time
	FullAt   time.Time
	// CheckDue is true when the 15-minute check is due (CheckDue).
	CheckDue bool
}

// CheckFailing reports whether the last failed integrity check still
// stands: no check of the same speed or a stronger one has passed since.
// A connectivity pass does not clear a failed full check, since it does
// not read the objects the full check found bad.
func (r RepoRecord) CheckFailing() bool {
	if r.CheckFailedAt.IsZero() {
		return false
	}
	if r.CheckKind == "full" {
		return !r.FullAt.After(r.CheckFailedAt)
	}
	return !r.PassedAt.After(r.CheckFailedAt)
}

// Connect connects to the Postgres at url without running the
// migrations: for an operator's tool, which reads what the server wrote
// and must never move the schema of a database a server of another
// version owns. Close releases the pool.
func Connect(ctx context.Context, url string) (*Store, error) {
	pool, err := newPool(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("refstore: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("refstore: connect: %w", err)
	}
	return &Store{pool: pool}, nil
}

// RecordCheckFailure stores a failed integrity check of the repo: kind is
// "connectivity" or "full". The pass that clears it is recorded in
// repo_checks by RecordCheck.
func (s *Store) RecordCheckFailure(ctx context.Context, repoID, kind, msg string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO repo_shadow (repo_id, check_kind, check_error, check_failed_at)
		 VALUES ($1, $2, $3, clock_timestamp())
		 ON CONFLICT (repo_id) DO UPDATE SET check_kind = excluded.check_kind,
		   check_error = excluded.check_error, check_failed_at = excluded.check_failed_at`,
		repoID, kind, msg)
	if err != nil {
		return fmt.Errorf("refstore: record check failure of %s: %w", repoID, err)
	}
	return nil
}

// RepoRecords lists every repo with a repo_state row or a check record,
// by id.
func (s *Store) RepoRecords(ctx context.Context) ([]RepoRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT coalesce(s.repo_id, sh.repo_id),
		        CASE WHEN m.repo_id IS NOT NULL THEN m.repo_id
		             WHEN EXISTS (SELECT 1 FROM repo_stores o WHERE o.repo_id = s.repo_id) THEN ''
		             ELSE coalesce(s.repo_id, sh.repo_id) END,
		        CASE WHEN isfinite(s.purge_after) THEN s.purge_after END, s.purge_after = 'infinity',
		        s.repo_id IS NOT NULL, coalesce(s.version, 0), s.deleted_at,
		        (SELECT count(*) FROM repo_refs r WHERE r.repo_id = s.repo_id AND r.target IS NOT NULL),
		        coalesce(sh.check_kind, ''), coalesce(sh.check_error, ''),
		        sh.check_failed_at, c.passed_at, c.full_at,
		        s.repo_id IS NOT NULL AND `+checkDueSQL+`
		 FROM repo_state s
		 FULL OUTER JOIN repo_shadow sh ON sh.repo_id = s.repo_id
		 LEFT JOIN repo_checks c ON c.repo_id = s.repo_id
		 LEFT JOIN repo_stores m ON m.store_id = s.repo_id
		 ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("refstore: repo records: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RepoRecord, error) {
		var (
			r                                       RepoRecord
			deleted, checkFailed, pass, full, purge *time.Time
			held                                    *bool
		)
		err := row.Scan(&r.RepoID, &r.Repo, &purge, &held, &r.Stored, &r.Version, &deleted, &r.Refs,
			&r.CheckKind, &r.CheckError, &checkFailed, &pass, &full, &r.CheckDue)
		r.Deleted = deleted != nil
		r.PurgeAfter, r.PurgeHeld = orZero(purge), held != nil && *held
		r.DeletedAt, r.CheckFailedAt, r.PassedAt, r.FullAt = orZero(deleted), orZero(checkFailed), orZero(pass), orZero(full)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: repo records: %w", err)
	}
	return out, nil
}

// LiveRefs reads the repo's live ref rows and its version from one
// moment.
func (s *Store) LiveRefs(ctx context.Context, repoID string) ([]Ref, State, error) {
	sn, err := s.Snapshot(ctx, repoID)
	if err != nil {
		return nil, State{}, err
	}
	defer sn.Close(ctx)
	refs, err := sn.LiveRefs(ctx)
	if err != nil {
		return nil, State{}, err
	}
	return refs, sn.State, nil
}

func orZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// PackBytes is the size of the repo's live packs: about what a rebuild
// downloads, for sizing the scratch space a job needs.
func (s *Store) PackBytes(ctx context.Context, repoID string) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx,
		`SELECT coalesce(sum(bytes), 0) FROM repo_packs WHERE repo_id = $1 AND replaced_by IS NULL`, repoID).Scan(&n); err != nil {
		return 0, fmt.Errorf("refstore: pack bytes of %s: %w", repoID, err)
	}
	return n, nil
}
