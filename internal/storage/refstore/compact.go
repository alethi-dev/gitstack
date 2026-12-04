package refstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrPacksChanged is returned by ReplacePacks when a pack it was asked to
// replace is no longer a live row of the repo: another compaction replaced
// it, or it never was one.
var ErrPacksChanged = errors.New("refstore: packs changed since they were read")

// AgedPack is a live pack and whether it is old enough to merge.
type AgedPack struct {
	PackFile
	// Old is true when the pack was added more than the asked age ago.
	Old bool
}

// LivePacksAged returns the repo's live packs, ordered by seq, each marked
// Old when it was added more than age ago by Postgres's clock: what a
// compaction plans from (docs/design/2026-10-17-cloud-storage.md,
// "Compaction", step 1). It takes no lock; the swap rechecks.
func (s *Store) LivePacksAged(ctx context.Context, repoID string, age time.Duration) ([]AgedPack, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT file, seq, bytes, objects, added < now() - make_interval(secs => $2)
		 FROM repo_packs WHERE repo_id = $1 AND replaced_by IS NULL
		 ORDER BY seq, file`, repoID, age.Seconds())
	if err != nil {
		return nil, fmt.Errorf("refstore: packs of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AgedPack, error) {
		var p AgedPack
		err := r.Scan(&p.File, &p.Seq, &p.Bytes, &p.Objects, &p.Old)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: packs of %s: %w", repoID, err)
	}
	return out, nil
}

// ReplacePacks records a compaction (step 4): repl, already uploaded and
// verified to hold every object of the old packs, becomes a live pack, and
// each old pack becomes a tombstone that names repl in replaced_by. Old
// rows are never deleted here; the tombstone cleanup deletes them and
// their files once they are old enough (repocache.MinDeleteAge).
//
// repl's seq is the highest seq among the packs it replaces, so a cache
// that lacks any of them (its version is below that pack's seq) finds repl
// among the packs added after its version, whether or not the old rows
// still exist. No ref changes, so the repo's version does not move and a
// current cache stays current: it holds every object already. The repo's
// swap count rises, and the old rows record it (replaced_swap), which is
// what integrity checks and the tombstone cleanup compare.
//
// It runs under the repo's write lease, fenced like Commit, and refuses
// with ErrPacksChanged unless every old pack is still a live row, so two
// compactions can never both replace one pack, and with ErrPackSwept when
// the orphan sweep claimed repl's files first. It returns repl's seq.
func (s *Store) ReplacePacks(ctx context.Context, l Lease, old []string, repl Pack) (int64, error) {
	old = slices.Compact(slices.Sorted(slices.Values(old)))
	if len(old) == 0 {
		return 0, errors.New("refstore: replace no packs")
	}
	if slices.Contains(old, repl.File) {
		return 0, fmt.Errorf("refstore: pack %s cannot replace itself", repl.File)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := lockFenced(ctx, tx, l); err != nil {
		return 0, err
	}
	if err := refuseSwept(ctx, tx, l.RepoID, []string{repl.File}); err != nil {
		return 0, err
	}
	var (
		live int
		seq  *int64
	)
	if err := tx.QueryRow(ctx,
		`SELECT count(*), max(seq) FROM repo_packs
		 WHERE repo_id = $1 AND file = ANY($2) AND replaced_by IS NULL`, l.RepoID, old).
		Scan(&live, &seq); err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	if live != len(old) || seq == nil {
		return 0, fmt.Errorf("%w: %s: %d of %d packs to replace are live", ErrPacksChanged, l.RepoID, live, len(old))
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO repo_packs (repo_id, file, seq, bytes, objects) VALUES ($1, $2, $3, $4, $5)`,
		l.RepoID, repl.File, *seq, repl.Bytes, repl.Objects); err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM repo_pack_uploads WHERE repo_id = $1 AND file = $2`, l.RepoID, repl.File); err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	// The repo's swap count, which integrity checks are judged by.
	var swap int64
	if err := tx.QueryRow(ctx,
		`UPDATE repo_state SET swaps = swaps + 1 WHERE repo_id = $1 RETURNING swaps`, l.RepoID).Scan(&swap); err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE repo_packs SET replaced_by = $3, replaced_at = clock_timestamp(), replaced_swap = $4
		 WHERE repo_id = $1 AND file = ANY($2)`, l.RepoID, old, repl.File, swap); err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("refstore: replace packs of %s: %w", l.RepoID, err)
	}
	return *seq, nil
}
