package refstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// AddPacks records packs already uploaded in full (both files stored)
// before any ref names their objects: a copy registers each pack as it
// lands, so a copy that fails later keeps what it stored. It is the
// commit step's pack insert on its own, with no ref line: under the
// repo's write lease, fenced like Commit, it refuses a pack the orphan
// sweep has claimed (ErrPackSwept), bumps the repo's version and gives
// the packs that version as their seq, so a cache that syncs past it
// fetches them, and deletes their upload records in the same
// transaction. From then on the rows name the files, so the sweep never
// takes them for orphans, and compaction, which copies every object of
// the packs it merges, keeps their objects. No ref moves: rule 2 is kept,
// since the refs that will reach these objects commit later.
//
// It is for a copy into the truth (repocache.Manager.Copy), which keeps
// no cache. The commit step under
// git's hook (repocache, write.go) must not use it as is: each AddPacks
// moves the version, and a cache whose write then commits at a version
// other than exactly its own plus one marks itself dirty (cache.committed)
// and rereads every ref on its next sync.
//
// It returns the repo's new version.
func (s *Store) AddPacks(ctx context.Context, l Lease, packs []Pack) (int64, error) {
	if len(packs) == 0 {
		return 0, errors.New("refstore: add no packs")
	}
	files := make([]string, len(packs))
	for i, p := range packs {
		files[i] = p.File
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("refstore: add packs to %s: %w", l.RepoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := lockFenced(ctx, tx, l); err != nil {
		return 0, err
	}
	if err := refuseSwept(ctx, tx, l.RepoID, files); err != nil {
		return 0, err
	}
	var version int64
	if err := tx.QueryRow(ctx,
		`UPDATE repo_state SET version = version + 1 WHERE repo_id = $1 RETURNING version`, l.RepoID).Scan(&version); err != nil {
		return 0, fmt.Errorf("refstore: add packs to %s: %w", l.RepoID, err)
	}
	b := &pgx.Batch{}
	for _, p := range packs {
		b.Queue(`INSERT INTO repo_packs (repo_id, file, seq, bytes, objects) VALUES ($1, $2, $3, $4, $5)`,
			l.RepoID, p.File, version, p.Bytes, p.Objects)
	}
	b.Queue(`DELETE FROM repo_pack_uploads WHERE repo_id = $1 AND file = ANY($2)`, l.RepoID, files)
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return 0, fmt.Errorf("refstore: add packs to %s: %w", l.RepoID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("refstore: add packs to %s: %w", l.RepoID, err)
	}
	return version, nil
}

// PacksAheadOfRefs returns the repo's live packs added after its refs
// last changed: packs AddPacks recorded for a write whose refs have not
// committed yet (a copy that failed after its upload). Every object in
// them is stored, so the next attempt need not upload it again. A pack
// recorded by Commit carries the version of the ref rows it committed
// with, so it never counts; nor does a pack whose write has since
// committed, since the ref rows are then newer than it. Compaction's pack
// takes the highest seq of those it replaces, so it counts when one of
// them did. Counting a pack too many (a ref row the tombstone cleanup
// dropped can lower the newest version) only costs a look at its index:
// every live pack's objects are stored.
func (s *Store) PacksAheadOfRefs(ctx context.Context, repoID string) ([]PackFile, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT file, seq, bytes, objects FROM repo_packs
		 WHERE repo_id = $1 AND replaced_by IS NULL
		   AND seq > (SELECT coalesce(max(version), 0) FROM repo_refs WHERE repo_id = $1)
		 ORDER BY seq, file`, repoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: packs ahead of the refs of %s: %w", repoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PackFile, error) {
		var p PackFile
		err := r.Scan(&p.File, &p.Seq, &p.Bytes, &p.Objects)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: packs ahead of the refs of %s: %w", repoID, err)
	}
	return out, nil
}
