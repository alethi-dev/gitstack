package refstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrNotDue is returned by Purge for a repo that is not deleted, or was
// deleted less than the purge age ago.
var ErrNotDue = errors.New("refstore: repo is not due for purge")

// purgeDueSQL is whether a repo_state row may be purged, with the age in
// seconds as $AGE: its own date when it has one (repo_stores' migration),
// else the age since its delete.
const purgeDueSQL = `(deleted_at IS NOT NULL AND CASE WHEN purge_after IS NOT NULL
	THEN purge_after < now() ELSE deleted_at < now() - make_interval(secs => $AGE) END)`

func purgeDue(ageArg string) string { return strings.ReplaceAll(purgeDueSQL, "$AGE", ageArg) }

// PurgeDue lists the repos deleted more than age ago, by Postgres's clock,
// and the stores whose own date has passed (ReleaseStore).
func (s *Store) PurgeDue(ctx context.Context, age time.Duration) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT repo_id FROM repo_state
		 WHERE `+purgeDue("$1")+` ORDER BY repo_id`, age.Seconds())
	if err != nil {
		return nil, fmt.Errorf("refstore: repos due for purge: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: repos due for purge: %w", err)
	}
	return out, nil
}

// Purge deletes every row of a repo deleted more than age ago, in one
// transaction under the repo's row lock: its refs, packs, pending pushes,
// upload records, sweep claims, anomalies, its record in repo_shadow
// (check failures, the last copy's version) and finally its repo_state row, and records the repo in repo_purged. The bucket files go
// after, by the caller, which then marks the purge finished
// (PurgeFinished); a purge that dies in between leaves the repo_purged row
// unfinished (UnfinishedPurges), for the next purge pass.
//
// The purge holds the repo's write lease for that transaction, the same
// way AcquireLease would take it: it refuses with ErrLeaseHeld while any
// other holding is live, so no write is in flight, and deleting the row
// ends every holding at once, so a server that held the lease before can
// commit nothing after (Commit finds no row). Repo ids are never reused,
// so no later repo can inherit what is left. ErrNotDue: not deleted, or
// not long enough ago; Restore and Purge never both win.
func (s *Store) Purge(ctx context.Context, repoID string, age time.Duration) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("refstore: purge %s: %w", repoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var due, leased bool
	err = tx.QueryRow(ctx,
		`SELECT `+purgeDue("$2")+`,
		        lease_holder IS NOT NULL AND coalesce(lease_expires > clock_timestamp(), false)
		 FROM repo_state WHERE repo_id = $1 FOR UPDATE`, repoID, age.Seconds()).Scan(&due, &leased)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	case err != nil:
		return fmt.Errorf("refstore: purge %s: %w", repoID, err)
	case !due:
		return fmt.Errorf("%w: %s", ErrNotDue, repoID)
	case leased:
		return fmt.Errorf("%w: %s: a write is in flight", ErrLeaseHeld, repoID)
	}
	// A purge deletes rows that no restore brings back: never while
	// deletes are paused, checked in the same transaction.
	if err := refusePaused(ctx, tx); err != nil {
		return fmt.Errorf("%w: purge of %s", err, repoID)
	}
	for _, q := range []string{
		`DELETE FROM repo_push_pending WHERE repo_id = $1`,
		`DELETE FROM repo_pack_sweeps WHERE repo_id = $1`,
		`DELETE FROM repo_pack_uploads WHERE repo_id = $1`,
		`DELETE FROM repo_ref_anomalies WHERE repo_id = $1`,
		`DELETE FROM repo_checks WHERE repo_id = $1`,
		`DELETE FROM repo_shadow WHERE repo_id = $1`,
		`DELETE FROM repo_packs WHERE repo_id = $1`,
		`DELETE FROM repo_refs WHERE repo_id = $1`,
		`DELETE FROM repo_state WHERE repo_id = $1`,
		`DELETE FROM repo_stores WHERE store_id = $1`,
		`INSERT INTO repo_purged (repo_id) VALUES ($1) ON CONFLICT (repo_id) DO NOTHING`,
	} {
		if _, err := tx.Exec(ctx, q, repoID); err != nil {
			return fmt.Errorf("refstore: purge %s: %w", repoID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("refstore: purge %s: %w", repoID, err)
	}
	return nil
}

// PackFilesNamed lists every pack file the repo's rows name: its pack
// rows (live and replaced), upload records and sweep claims, each once.
func (s *Store) PackFilesNamed(ctx context.Context, repoID string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT file FROM repo_packs WHERE repo_id = $1
		 UNION SELECT file FROM repo_pack_uploads WHERE repo_id = $1
		 UNION SELECT file FROM repo_pack_sweeps WHERE repo_id = $1
		 ORDER BY file`, repoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: pack files of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: pack files of %s: %w", repoID, err)
	}
	return out, nil
}

// UnfinishedPurges lists the purged repos whose bucket files the purge has
// not finished deleting (a purge that died after its rows went, or one
// held back by the delete pause), oldest purge first.
func (s *Store) UnfinishedPurges(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT repo_id FROM repo_purged WHERE files_deleted_at IS NULL ORDER BY purged_at, repo_id`)
	if err != nil {
		return nil, fmt.Errorf("refstore: unfinished purges: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: unfinished purges: %w", err)
	}
	return out, nil
}

// PurgeFinished records that the purge deleted every bucket file of the
// purged repo.
func (s *Store) PurgeFinished(ctx context.Context, repoID string) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE repo_purged SET files_deleted_at = clock_timestamp() WHERE repo_id = $1 AND files_deleted_at IS NULL`, repoID); err != nil {
		return fmt.Errorf("refstore: purge of %s finished: %w", repoID, err)
	}
	return nil
}

// PurgeUnfinished reports whether repo was purged and its files are not
// all deleted yet.
func (s *Store) PurgeUnfinished(ctx context.Context, repoID string) (bool, error) {
	var open bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM repo_purged WHERE repo_id = $1 AND files_deleted_at IS NULL)`, repoID).Scan(&open); err != nil {
		return false, fmt.Errorf("refstore: purged %s: %w", repoID, err)
	}
	return open, nil
}

// ErrRepoPurged is returned by CreateRepo for an id the purge removed.
var ErrRepoPurged = errors.New("refstore: repo id was purged")

// IsPurged reports whether the purge removed repo.
func (s *Store) IsPurged(ctx context.Context, repoID string) (bool, error) {
	var purged bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM repo_purged WHERE repo_id = $1)`, repoID).Scan(&purged); err != nil {
		return false, fmt.Errorf("refstore: purged %s: %w", repoID, err)
	}
	return purged, nil
}
