package refstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Ref is one ref row. Target "" is a tombstone: the ref was deleted at
// Version.
type Ref struct {
	Name    string
	Target  string
	Version int64
}

// PackFile is one repo_packs row.
type PackFile struct {
	File    string
	Seq     int64
	Bytes   int64
	Objects int
	// ReplacedBy names the pack compaction replaced this one with; "" for
	// a live pack. Only AllPacks reads it.
	ReplacedBy string
}

// Snapshot reads a repo's state, refs and packs from one moment: a
// REPEATABLE READ, read-only transaction (sync step 2), so a commit that
// lands while a sync reads is either wholly in the snapshot or wholly out
// of it. Close it when done.
type Snapshot struct {
	tx pgx.Tx
	// State is the repo's row as of the snapshot.
	State State
}

// Snapshot opens a snapshot of repo. It fails with ErrRepoNotFound or
// ErrRepoDeleted.
func (s *Store) Snapshot(ctx context.Context, repoID string) (*Snapshot, error) {
	return s.snapshot(ctx, repoID, false)
}

// StagedSnapshot is Snapshot of a store that may be set aside
// (StageStore), which Snapshot refuses.
func (s *Store) StagedSnapshot(ctx context.Context, storeID string) (*Snapshot, error) {
	return s.snapshot(ctx, storeID, true)
}

func (s *Store) snapshot(ctx context.Context, repoID string, aside bool) (*Snapshot, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("refstore: snapshot %s: %w", repoID, err)
	}
	st, err := readState(ctx, tx, repoID)
	if err == nil && st.Deleted && !aside {
		err = fmt.Errorf("%w: %s", ErrRepoDeleted, repoID)
	}
	if err != nil {
		tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return &Snapshot{tx: tx, State: st}, nil
}

// Close ends the snapshot's transaction.
func (sn *Snapshot) Close(ctx context.Context) {
	sn.tx.Rollback(context.WithoutCancel(ctx))
}

// RefsSince returns the rows changed after version after, tombstones
// included: what a cache at that version must apply.
func (sn *Snapshot) RefsSince(ctx context.Context, after int64) ([]Ref, error) {
	return sn.refs(ctx,
		`SELECT name, coalesce(target, ''), version FROM repo_refs
		 WHERE repo_id = $1 AND version > $2 ORDER BY name`, sn.State.RepoID, after)
}

// LiveRefs returns every ref that exists (no tombstones): what a cold or
// dirty cache sets.
func (sn *Snapshot) LiveRefs(ctx context.Context) ([]Ref, error) {
	return sn.refs(ctx,
		`SELECT name, target, version FROM repo_refs
		 WHERE repo_id = $1 AND target IS NOT NULL ORDER BY name`, sn.State.RepoID)
}

func (sn *Snapshot) refs(ctx context.Context, q string, args ...any) ([]Ref, error) {
	rows, err := sn.tx.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("refstore: refs of %s: %w", sn.State.RepoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Ref, error) {
		var ref Ref
		err := r.Scan(&ref.Name, &ref.Target, &ref.Version)
		return ref, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: refs of %s: %w", sn.State.RepoID, err)
	}
	return out, nil
}

// PacksSince returns the live packs a cache at version after lacks: the
// packs added after it, with each one compaction has since replaced
// swapped for the pack that replaced it (following the chain to a live
// one). Ordered by seq.
func (sn *Snapshot) PacksSince(ctx context.Context, after int64) ([]PackFile, error) {
	return sn.packs(ctx,
		`WITH RECURSIVE chain AS (
		   SELECT file, replaced_by FROM repo_packs WHERE repo_id = $1 AND seq > $2
		   UNION
		   SELECT p.file, p.replaced_by FROM repo_packs p
		     JOIN chain c ON p.repo_id = $1 AND p.file = c.replaced_by
		 )
		 SELECT p.file, p.seq, p.bytes, p.objects
		 FROM repo_packs p JOIN (SELECT DISTINCT file FROM chain) c ON p.file = c.file
		 WHERE p.repo_id = $1 AND p.replaced_by IS NULL
		 ORDER BY p.seq, p.file`, sn.State.RepoID, after)
}

// LivePacks returns every pack compaction has not replaced: together they
// hold every object of the repo.
func (sn *Snapshot) LivePacks(ctx context.Context) ([]PackFile, error) {
	return sn.packs(ctx,
		`SELECT file, seq, bytes, objects FROM repo_packs
		 WHERE repo_id = $1 AND replaced_by IS NULL ORDER BY seq, file`, sn.State.RepoID)
}

// AllPacks returns every pack row of the repo, live and replaced, ordered
// by seq: every file in the bucket a row still accounts for.
func (sn *Snapshot) AllPacks(ctx context.Context) ([]PackFile, error) {
	rows, err := sn.tx.Query(ctx,
		`SELECT file, seq, bytes, objects, coalesce(replaced_by, '') FROM repo_packs
		 WHERE repo_id = $1 ORDER BY seq, file`, sn.State.RepoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: packs of %s: %w", sn.State.RepoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PackFile, error) {
		var p PackFile
		err := r.Scan(&p.File, &p.Seq, &p.Bytes, &p.Objects, &p.ReplacedBy)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: packs of %s: %w", sn.State.RepoID, err)
	}
	return out, nil
}

func (sn *Snapshot) packs(ctx context.Context, q string, args ...any) ([]PackFile, error) {
	rows, err := sn.tx.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("refstore: packs of %s: %w", sn.State.RepoID, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PackFile, error) {
		var p PackFile
		err := r.Scan(&p.File, &p.Seq, &p.Bytes, &p.Objects)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: packs of %s: %w", sn.State.RepoID, err)
	}
	return out, nil
}
