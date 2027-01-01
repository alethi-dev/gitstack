package refstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// A repo's store is the repo_state row, refs, packs and bucket prefix that
// hold its data (docs/design/2026-12-26-rewrite-landed-history.md, "A
// repo's storage gets its own id"). It is the repo's own id until a
// history rewrite moves the repo to a store built beside the old one.
// Everything else in this package takes a store's id where it says
// repoID.
//
// At most one store of a repo is live. The others are marked deleted: the
// ones a rewrite replaced, and the ones staged for a rewrite that has not
// been applied. So a server that still goes to a replaced store is told
// ErrRepoDeleted, never served, and asks StoreOf where the repo went.

var (
	// ErrStoreBusy is SwitchStore's refusal while a push to the store is
	// not finished (a pending-push row).
	ErrStoreBusy = errors.New("refstore: a push to the repo is not finished")
	// ErrStoreMoved is SwitchStore's refusal when the store changed after
	// the caller read the version it built the new one from.
	ErrStoreMoved = errors.New("refstore: the repo changed")
	// ErrNotStaged is SwitchStore's refusal of a target that is not a
	// store kept aside: it is live, or gone.
	ErrNotStaged = errors.New("refstore: not a store kept aside")
)

// StoreOf is the id of the store that holds repoID's data: repoID itself
// unless a rewrite moved it. It says nothing about whether the store is
// live, or exists.
func (s *Store) StoreOf(ctx context.Context, repoID string) (string, error) {
	var id string
	if err := s.pool.QueryRow(ctx,
		`SELECT coalesce((SELECT store_id FROM repo_stores WHERE repo_id = $1), $1)`, repoID).Scan(&id); err != nil {
		return "", fmt.Errorf("refstore: store of %s: %w", repoID, err)
	}
	return id, nil
}

// MovedStores is every repo whose data is not under its own id, as repo id
// to store id.
func (s *Store) MovedStores(ctx context.Context) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT repo_id, store_id FROM repo_stores`)
	if err != nil {
		return nil, fmt.Errorf("refstore: moved stores: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var repo, store string
		if err := rows.Scan(&repo, &store); err != nil {
			return nil, fmt.Errorf("refstore: moved stores: %w", err)
		}
		out[repo] = store
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("refstore: moved stores: %w", err)
	}
	return out, nil
}

// CreateStaged is CreateRepo for a store being built for a rewrite. The
// store takes writes until StageStore sets it aside, and has a purge date
// from its first moment, keep from now: RetireStaged marks one deleted
// whose builder died before StageStore, so none is ever left live with no
// repo to belong to.
func (s *Store) CreateStaged(ctx context.Context, storeID, defaultBranch string, keep time.Duration) error {
	secs := keep.Seconds()
	return s.createRepo(ctx, storeID, defaultBranch, &secs)
}

// RetireStaged marks deleted every store still being built past its purge
// date (CreateStaged), and returns their ids. The purge takes them from
// there.
func (s *Store) RetireStaged(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`UPDATE repo_state SET deleted_at = now() WHERE deleted_at IS NULL AND purge_after < now() RETURNING repo_id`)
	if err != nil {
		return nil, fmt.Errorf("refstore: retire staged stores: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: retire staged stores: %w", err)
	}
	return out, nil
}

// StageStore sets a store aside, unserved, until SwitchStore makes it a
// repo's: it is marked deleted, and purged once keep has passed.
func (s *Store) StageStore(ctx context.Context, storeID string, keep time.Duration) error {
	return s.retire(ctx, storeID, keep, false)
}

// ReleaseStore lets the purge take a store that is marked deleted once
// keep has passed from now. SwitchStore holds the store it replaces until
// this is called.
func (s *Store) ReleaseStore(ctx context.Context, storeID string, keep time.Duration) error {
	return s.retire(ctx, storeID, keep, true)
}

func (s *Store) retire(ctx context.Context, storeID string, keep time.Duration, already bool) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE repo_state SET deleted_at = coalesce(deleted_at, now()), purge_after = now() + make_interval(secs => $2)
		 WHERE repo_id = $1 AND (deleted_at IS NOT NULL OR NOT $3)`, storeID, keep.Seconds(), already)
	if err != nil {
		return fmt.Errorf("refstore: set store %s aside: %w", storeID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrNotStaged, storeID)
	}
	return nil
}

// Tx is SwitchStore's transaction, for a caller that may not import the
// Postgres driver to pass on to one that may (the review data).
type Tx = pgx.Tx

// RefsOn is a store's live refs, read on SwitchStore's transaction.
func RefsOn(ctx context.Context, tx Tx, storeID string) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT name, target FROM repo_refs WHERE repo_id = $1 AND target IS NOT NULL AND target <> ''`, storeID)
	if err != nil {
		return nil, fmt.Errorf("refstore: refs of %s: %w", storeID, err)
	}
	out := map[string]string{}
	var name, target string
	if _, err := pgx.ForEachRow(rows, []any{&name, &target}, func() error {
		out[name] = target
		return nil
	}); err != nil {
		return nil, fmt.Errorf("refstore: refs of %s: %w", storeID, err)
	}
	return out, nil
}

// Switch is one move of a repo to another store.
type Switch struct {
	// RepoID is the repo, and Lease the write lease its current store is
	// held under.
	RepoID string
	Lease  Lease
	// Version is the current store's version when the caller read the
	// refs it built To from.
	Version int64
	// To is the store to move to: one StageStore set aside, or, to undo a
	// move, the one the repo had before.
	To string
}

// SwitchStore moves a repo to another store, in one transaction: To goes
// live, the current store is marked deleted and held from the purge
// (ReleaseStore), and during runs, so what it writes on tx changes with
// the store or not at all. An error from during rolls everything back and
// is returned as it is.
//
// It is fenced by the lease on the current store, so no write is in
// flight, and it refuses a store that has moved on from sw.Version
// (ErrStoreMoved) or has an unfinished push (ErrStoreBusy). The lease is
// still the caller's to release.
//
// The version carries on from the store it replaces, so a repo's version
// never goes back, whichever store it is read from.
//
// A commit whose answer is lost may have happened: the caller reads
// StoreOf before it tries again.
func (s *Store) SwitchStore(ctx context.Context, sw Switch, during func(ctx context.Context, tx Tx) error) error {
	from := sw.Lease.RepoID
	if from == sw.To {
		return fmt.Errorf("refstore: switch %s: already on store %s", sw.RepoID, sw.To)
	}
	fail := func(err error) error { return fmt.Errorf("refstore: switch %s to store %s: %w", sw.RepoID, sw.To, err) }
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))

	var (
		current string
		version int64
		deleted bool
		row     leaseRow
	)
	if err := tx.QueryRow(ctx,
		`SELECT coalesce((SELECT store_id FROM repo_stores WHERE repo_id = $2), $2), version, deleted_at IS NOT NULL,
		        lease_holder, lease_epoch, lease_expires, clock_timestamp()
		 FROM repo_state WHERE repo_id = $1 FOR UPDATE`, from, sw.RepoID).
		Scan(&current, &version, &deleted, &row.holder, &row.epoch, &row.expires, &row.now); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrRepoNotFound, from)
		}
		return fail(err)
	}
	switch {
	case deleted:
		return fmt.Errorf("%w: %s", ErrRepoDeleted, from)
	case current != from:
		return fail(fmt.Errorf("%w: its store is %s, not %s", ErrStoreMoved, current, from))
	case !row.live(sw.Lease):
		return row.lost(sw.Lease)
	case version != sw.Version:
		return fail(fmt.Errorf("%w: version %d, built from %d", ErrStoreMoved, version, sw.Version))
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repo_push_pending WHERE repo_id = $1)`, from).Scan(&busy); err != nil {
		return fail(err)
	}
	if busy {
		return fail(ErrStoreBusy)
	}

	tag, err := tx.Exec(ctx,
		`UPDATE repo_state SET deleted_at = NULL, purge_after = NULL, version = greatest(version, $2) + 1
		 WHERE repo_id = $1 AND deleted_at IS NOT NULL`, sw.To, version)
	if err != nil {
		return fail(err)
	}
	if tag.RowsAffected() == 0 {
		return fail(ErrNotStaged)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE repo_state SET deleted_at = now(), purge_after = 'infinity' WHERE repo_id = $1`, from); err != nil {
		return fail(err)
	}
	point, args := `INSERT INTO repo_stores (repo_id, store_id) VALUES ($1, $2)
		ON CONFLICT (repo_id) DO UPDATE SET store_id = excluded.store_id`, []any{sw.RepoID, sw.To}
	if sw.To == sw.RepoID {
		point, args = `DELETE FROM repo_stores WHERE repo_id = $1`, []any{sw.RepoID}
	}
	if _, err := tx.Exec(ctx, point, args...); err != nil {
		return fail(err)
	}
	if during != nil {
		if err := during(ctx, tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(err)
	}
	return nil
}
