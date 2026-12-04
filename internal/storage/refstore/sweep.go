package refstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrPackSwept is returned by Commit and ReplacePacks for a pack the
// orphan sweep has claimed: its files are deleted, or about to be, so no
// row may name it. The upload is lost; a retry uploads under a fresh name.
var ErrPackSwept = errors.New("refstore: pack file swept as an orphan")

// BeginUpload records that an upload of file is about to start, before
// any byte of it is put in the bucket: the evidence the orphan sweep needs
// to delete the file if its commit never comes. It takes the repo's row
// lock, so it fails with ErrRepoNotFound for a repo with no row (purged,
// or unknown to this database), and nothing is uploaded for it. Commit and
// ReplacePacks delete the row in the transaction that records the pack.
//
// It is one statement, so one round trip: the lock and the insert run in
// the statement's own transaction, which holds the row lock until it
// commits, as the BEGIN, lock, insert and COMMIT it replaces did.
func (s *Store) BeginUpload(ctx context.Context, repoID, file string) error {
	tag, err := s.pool.Exec(ctx,
		`WITH locked AS (SELECT repo_id FROM repo_state WHERE repo_id = $1 FOR UPDATE)
		 INSERT INTO repo_pack_uploads (repo_id, file) SELECT repo_id, $2 FROM locked`, repoID, file)
	if err != nil {
		return fmt.Errorf("refstore: begin upload to %s: %w", repoID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	return nil
}

// Orphans is what ClaimOrphans found among the files it was given.
type Orphans struct {
	// Claimed are the files the sweep may now delete: an upload was
	// recorded for each, no pack row names it, and it is now claimed.
	Claimed []string
	// Unknown are the files with neither an upload record nor a pack
	// row. Nothing proves they are orphans, so they are never deleted.
	Unknown []string
}

// ClaimOrphans is the orphan sweep's check and claim, in one transaction
// under the repo's row lock (the lock Commit and ReplacePacks take before
// they record a pack). Of files, it claims those that an upload record
// (BeginUpload) names and no repo_packs row, live or replaced, does, and
// records each in repo_pack_sweeps. From the moment it commits, no row can
// ever name a claimed file, so the sweep may delete it: an upload whose
// commit comes later is refused with ErrPackSwept. Files claimed by an
// earlier run that died before deleting them are claimed again. Files with
// no upload record and no pack row come back as Unknown: deletion needs
// positive evidence.
//
// It fails with ErrRepoNotFound when the repo has no row.
func (s *Store) ClaimOrphans(ctx context.Context, repoID string, files []string) (Orphans, error) {
	if len(files) == 0 {
		return Orphans{}, nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return Orphans{}, fmt.Errorf("refstore: claim orphans of %s: %w", repoID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockRepo(ctx, tx, repoID); err != nil {
		return Orphans{}, err
	}
	rows, err := tx.Query(ctx,
		`SELECT f, EXISTS (SELECT 1 FROM repo_pack_uploads u WHERE u.repo_id = $1 AND u.file = f)
		 FROM unnest($2::text[]) AS f
		 WHERE NOT EXISTS (SELECT 1 FROM repo_packs p WHERE p.repo_id = $1 AND p.file = f)
		 ORDER BY f`, repoID, files)
	if err != nil {
		return Orphans{}, fmt.Errorf("refstore: claim orphans of %s: %w", repoID, err)
	}
	var out Orphans
	var (
		file     string
		recorded bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&file, &recorded}, func() error {
		if recorded {
			out.Claimed = append(out.Claimed, file)
		} else {
			out.Unknown = append(out.Unknown, file)
		}
		return nil
	}); err != nil {
		return Orphans{}, fmt.Errorf("refstore: claim orphans of %s: %w", repoID, err)
	}
	if len(out.Claimed) > 0 {
		if _, err := tx.Exec(ctx,
			`INSERT INTO repo_pack_sweeps (repo_id, file) SELECT $1, unnest($2::text[])
			 ON CONFLICT (repo_id, file) DO NOTHING`, repoID, out.Claimed); err != nil {
			return Orphans{}, fmt.Errorf("refstore: claim orphans of %s: %w", repoID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Orphans{}, fmt.Errorf("refstore: claim orphans of %s: %w", repoID, err)
	}
	return out, nil
}

// FindOrphans is ClaimOrphans without the claim: what the sweep would
// claim of files now, for a sweep held back by the delete pause and for
// the summary an operator reads before resuming deletes. It writes
// nothing and takes no lock, so its answer can be stale by the time it
// is read. It fails with ErrRepoNotFound when the repo has no row.
func (s *Store) FindOrphans(ctx context.Context, repoID string, files []string) (Orphans, error) {
	if len(files) == 0 {
		return Orphans{}, nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repo_state WHERE repo_id = $1)`, repoID).Scan(&exists); err != nil {
		return Orphans{}, fmt.Errorf("refstore: find orphans of %s: %w", repoID, err)
	}
	if !exists {
		return Orphans{}, fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	rows, err := s.pool.Query(ctx,
		`SELECT f, EXISTS (SELECT 1 FROM repo_pack_uploads u WHERE u.repo_id = $1 AND u.file = f)
		 FROM unnest($2::text[]) AS f
		 WHERE NOT EXISTS (SELECT 1 FROM repo_packs p WHERE p.repo_id = $1 AND p.file = f)
		 ORDER BY f`, repoID, files)
	if err != nil {
		return Orphans{}, fmt.Errorf("refstore: find orphans of %s: %w", repoID, err)
	}
	var out Orphans
	var (
		file     string
		recorded bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&file, &recorded}, func() error {
		if recorded {
			out.Claimed = append(out.Claimed, file)
		} else {
			out.Unknown = append(out.Unknown, file)
		}
		return nil
	}); err != nil {
		return Orphans{}, fmt.Errorf("refstore: find orphans of %s: %w", repoID, err)
	}
	return out, nil
}

// FileKnown reports whether a row of this database names the repo's pack
// file: a pack row, live or replaced, an upload record or a sweep claim.
func (s *Store) FileKnown(ctx context.Context, repoID, file string) (bool, error) {
	var known bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM repo_packs WHERE repo_id = $1 AND file = $2)
		     OR EXISTS (SELECT 1 FROM repo_pack_uploads WHERE repo_id = $1 AND file = $2)
		     OR EXISTS (SELECT 1 FROM repo_pack_sweeps WHERE repo_id = $1 AND file = $2)`, repoID, file).Scan(&known); err != nil {
		return false, fmt.Errorf("refstore: file %s of %s: %w", file, repoID, err)
	}
	return known, nil
}

// OldUploads lists the upload records started more than age ago, by
// Postgres's clock, oldest first: the orphan sweep's work list. Only the
// repos in repos are listed when it is not nil (tests scope a sweep to
// their own repos). A record stands for an upload that has not committed,
// since the commit that records its pack drops it.
func (s *Store) OldUploads(ctx context.Context, age time.Duration, repos []string) ([]FileRecord, error) {
	q := `SELECT repo_id, file, started FROM repo_pack_uploads
	      WHERE started < clock_timestamp() - make_interval(secs => $1)`
	args := []any{age.Seconds()}
	if repos != nil {
		q += ` AND repo_id = ANY($2)`
		args = append(args, repos)
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY started, repo_id, file`, args...)
	if err != nil {
		return nil, fmt.Errorf("refstore: old uploads: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileRecord, error) {
		var f FileRecord
		err := r.Scan(&f.RepoID, &f.File, &f.At)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("refstore: old uploads: %w", err)
	}
	return out, nil
}

// EndUploads deletes upload records once the sweep has deleted their
// files.
func (s *Store) EndUploads(ctx context.Context, repoID string, files []string) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM repo_pack_uploads WHERE repo_id = $1 AND file = ANY($2)`, repoID, files); err != nil {
		return fmt.Errorf("refstore: end uploads to %s: %w", repoID, err)
	}
	return nil
}

// UploadsOf lists the repo's upload records as of the snapshot.
func (sn *Snapshot) UploadsOf(ctx context.Context) ([]string, error) {
	rows, err := sn.tx.Query(ctx,
		`SELECT file FROM repo_pack_uploads WHERE repo_id = $1 ORDER BY file`, sn.State.RepoID)
	if err != nil {
		return nil, fmt.Errorf("refstore: uploads of %s: %w", sn.State.RepoID, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("refstore: uploads of %s: %w", sn.State.RepoID, err)
	}
	return out, nil
}

// refuseSwept fails with ErrPackSwept when the sweep claimed any of files.
// The caller holds the repo's row lock, so no claim can land after the
// check and before its commit.
func refuseSwept(ctx context.Context, tx pgx.Tx, repoID string, files []string) error {
	if len(files) == 0 {
		return nil
	}
	var swept []string
	rows, err := tx.Query(ctx,
		`SELECT file FROM repo_pack_sweeps WHERE repo_id = $1 AND file = ANY($2) ORDER BY file`, repoID, files)
	if err == nil {
		swept, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return fmt.Errorf("refstore: check swept packs of %s: %w", repoID, err)
	}
	if len(swept) > 0 {
		return fmt.Errorf("%w: %s: %v", ErrPackSwept, repoID, swept)
	}
	return nil
}

// Identity names one Postgres database: its cluster's system identifier
// (pg_control_system()) and its name. A copy made with CREATE DATABASE
// ... TEMPLATE has another name; a dump restored into another cluster has
// another system identifier.
type Identity struct {
	SystemID string
	Database string
}

// Empty reports an identity that was never recorded.
func (i Identity) Empty() bool { return i.SystemID == "" && i.Database == "" }

func (i Identity) String() string { return i.SystemID + "/" + i.Database }

// LiveIdentity is the identity of the database this store is connected
// to. It needs EXECUTE on pg_control_system(), which superusers and
// pg_monitor have.
func (s *Store) LiveIdentity(ctx context.Context) (Identity, error) {
	var id Identity
	if err := s.pool.QueryRow(ctx,
		`SELECT system_identifier::text, current_database() FROM pg_control_system()`).Scan(&id.SystemID, &id.Database); err != nil {
		return Identity{}, fmt.Errorf("refstore: this database's identity (pg_control_system()): %w", err)
	}
	return id, nil
}

// Binding is the database's half of the bucket binding.
type Binding struct {
	// ID is the binding id, "" when the database has no binding.
	ID string
	// Identity is the database the binding was made for; empty for a row
	// from before identities were recorded.
	Identity Identity
}

// Binding reads the database's binding row; ID "" when it has none.
func (s *Store) Binding(ctx context.Context) (Binding, error) {
	var (
		b        Binding
		sys, dbn *string
	)
	err := s.pool.QueryRow(ctx, `SELECT bucket, system_identifier, database_name FROM storage_binding`).Scan(&b.ID, &sys, &dbn)
	if errors.Is(err, pgx.ErrNoRows) {
		return Binding{}, nil
	}
	if err != nil {
		return Binding{}, fmt.Errorf("refstore: storage binding: %w", err)
	}
	if sys != nil {
		b.Identity.SystemID = *sys
	}
	if dbn != nil {
		b.Identity.Database = *dbn
	}
	return b, nil
}

// BindingID returns the id of the bucket this database owns, or "" when it
// has none yet.
func (s *Store) BindingID(ctx context.Context) (string, error) {
	b, err := s.Binding(ctx)
	return b.ID, err
}

// CreateBinding stores b as the bucket this database owns unless a row is
// stored already, and returns the stored row either way.
func (s *Store) CreateBinding(ctx context.Context, b Binding) (Binding, error) {
	if b.ID == "" {
		return Binding{}, errors.New("refstore: empty binding id")
	}
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO storage_binding (bucket, system_identifier, database_name) VALUES ($1, $2, $3) ON CONFLICT (one) DO NOTHING`,
		b.ID, nullable(b.Identity.SystemID), nullable(b.Identity.Database)); err != nil {
		return Binding{}, fmt.Errorf("refstore: storage binding: %w", err)
	}
	return s.Binding(ctx)
}

// SetBindingIdentity records id as the database the binding with this
// binding id belongs to: the operator's adopt after a copy, a restore or
// a binding from before identities were recorded.
func (s *Store) SetBindingIdentity(ctx context.Context, bindingID string, id Identity) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE storage_binding SET system_identifier = $2, database_name = $3 WHERE bucket = $1`,
		bindingID, id.SystemID, id.Database)
	if err != nil {
		return fmt.Errorf("refstore: storage binding: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("refstore: no binding %s", bindingID)
	}
	return nil
}

// lockRepo takes repo_state's row lock inside tx, with no lease check.
func lockRepo(ctx context.Context, tx pgx.Tx, repoID string) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM repo_state WHERE repo_id = $1 FOR UPDATE`, repoID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrRepoNotFound, repoID)
	}
	if err != nil {
		return fmt.Errorf("refstore: lock %s: %w", repoID, err)
	}
	return nil
}
