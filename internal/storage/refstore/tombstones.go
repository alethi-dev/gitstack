package refstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DropTombstones deletes the repo's tombstones (rows of deleted refs) at
// version upTo or older and raises tombstone_horizon to upTo, in one
// transaction. A cache older than the horizon has missed a delete it can
// no longer read, so its next sync cold-fills instead. It changes no live
// ref and needs no lease: it takes the same row lock as Commit, so the
// two never interleave.
func (s *Store) DropTombstones(ctx context.Context, repoID string, upTo int64) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	version, err := lockState(ctx, tx, repoID)
	if err != nil {
		return 0, err
	}
	if upTo > version {
		return 0, fmt.Errorf("refstore: drop tombstones of %s up to %d: the repo is at %d", repoID, upTo, version)
	}
	n, err := dropTombstones(ctx, tx, repoID, upTo)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	return n, nil
}

// DropTombstonesOlderThan is the tombstone cleanup's ref half: it drops the
// tombstones that changed more than age ago, by Postgres's clock, with
// DropTombstones' horizon rule. upTo is the newest such tombstone's
// version. Commit stamps rows under the row lock, so every tombstone at or
// below upTo is about that old too; one that is younger only makes caches
// older than the horizon cold-fill a little sooner, never misses a delete.
// It returns the number dropped and the horizon afterwards.
func (s *Store) DropTombstonesOlderThan(ctx context.Context, repoID string, age time.Duration) (int64, int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := lockState(ctx, tx, repoID); err != nil {
		return 0, 0, err
	}
	var upTo, horizon int64
	if err := tx.QueryRow(ctx,
		`SELECT coalesce(max(r.version), 0), s.tombstone_horizon
		 FROM repo_state s LEFT JOIN repo_refs r
		   ON r.repo_id = s.repo_id AND r.target IS NULL
		  AND r.changed < now() - make_interval(secs => $2)
		 WHERE s.repo_id = $1 GROUP BY s.tombstone_horizon`, repoID, age.Seconds()).
		Scan(&upTo, &horizon); err != nil {
		return 0, 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	if upTo == 0 {
		return 0, horizon, nil
	}
	n, err := dropTombstones(ctx, tx, repoID, upTo)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	return n, max(horizon, upTo), nil
}

// dropTombstones is DropTombstones' writes, inside tx with the row lock
// held.
func dropTombstones(ctx context.Context, tx pgx.Tx, repoID string, upTo int64) (int64, error) {
	tag, err := tx.Exec(ctx,
		`DELETE FROM repo_refs WHERE repo_id = $1 AND target IS NULL AND version <= $2`, repoID, upTo)
	if err != nil {
		return 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE repo_state SET tombstone_horizon = greatest(tombstone_horizon, $2) WHERE repo_id = $1`,
		repoID, upTo); err != nil {
		return 0, fmt.Errorf("refstore: drop tombstones of %s: %w", repoID, err)
	}
	return tag.RowsAffected(), nil
}

// lockState takes repo_state's row lock inside tx, with no lease check,
// and returns the repo's version.
func lockState(ctx context.Context, tx pgx.Tx, repoID string) (int64, error) {
	var version int64
	err := tx.QueryRow(ctx, `SELECT version FROM repo_state WHERE repo_id = $1 FOR UPDATE`, repoID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	if err != nil {
		return 0, fmt.Errorf("refstore: lock %s: %w", repoID, err)
	}
	return version, nil
}

// ReplacedPack is a pack tombstone: a row compaction replaced.
type ReplacedPack struct {
	File string
	// Live is the live pack at the end of its replaced_by chain, the one
	// that now holds its objects; "" when the chain ends at no live row,
	// which compaction never leaves.
	Live string
	// Covered is true once a full integrity check passed on a snapshot
	// that already showed this swap (by the repo's swap count, not a
	// clock), so the pack that took its objects has been read and checked
	// from the bucket.
	Covered bool
}

// ReplacedPacksOlderThan lists the repo's pack tombstones replaced more
// than age ago, by Postgres's clock (the age gate is the only use of a
// clock here), oldest swap first, each with the live
// pack its objects are in now and whether a full check covers the swap.
func (s *Store) ReplacedPacksOlderThan(ctx context.Context, repoID string, age time.Duration) ([]ReplacedPack, error) {
	var full *int64
	err := s.pool.QueryRow(ctx, `SELECT full_swaps FROM repo_checks WHERE repo_id = $1`, repoID).Scan(&full)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("refstore: checks of %s: %w", repoID, err)
	}
	rows, err := s.pool.Query(ctx,
		`SELECT file, coalesce(replaced_by, ''), coalesce(replaced_at < now() - make_interval(secs => $2), false),
		        replaced_swap
		 FROM repo_packs WHERE repo_id = $1 ORDER BY replaced_at NULLS LAST, file`, repoID, age.Seconds())
	if err != nil {
		return nil, fmt.Errorf("refstore: replaced packs of %s: %w", repoID, err)
	}
	var (
		order   []string
		next    = map[string]string{}
		old     = map[string]bool{}
		covered = map[string]bool{}
	)
	var (
		file, by string
		due      bool
		swap     *int64
	)
	if _, err := pgx.ForEachRow(rows, []any{&file, &by, &due, &swap}, func() error {
		order = append(order, file)
		next[file] = by
		old[file] = due
		covered[file] = swap != nil && full != nil && *swap <= *full
		return nil
	}); err != nil {
		return nil, fmt.Errorf("refstore: replaced packs of %s: %w", repoID, err)
	}
	var out []ReplacedPack
	for _, f := range order {
		if next[f] == "" || !old[f] {
			continue
		}
		p := ReplacedPack{File: f, Covered: covered[f]}
		// Follow replaced_by to a live row; a missing link or a loop ends
		// at no live pack.
		cur, seen := next[f], map[string]bool{f: true}
		for {
			by, ok := next[cur]
			if !ok || seen[cur] {
				break
			}
			if by == "" {
				p.Live = cur
				break
			}
			seen[cur] = true
			cur = by
		}
		out = append(out, p)
	}
	return out, nil
}

// DropReplacedPack deletes a pack tombstone's row, once the cleanup has
// deleted its files. It never deletes a live pack's row: a file no row
// replaced is not a tombstone.
func (s *Store) DropReplacedPack(ctx context.Context, repoID, file string) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM repo_packs WHERE repo_id = $1 AND file = $2 AND replaced_by IS NOT NULL`, repoID, file); err != nil {
		return fmt.Errorf("refstore: drop pack tombstone %s of %s: %w", file, repoID, err)
	}
	return nil
}
