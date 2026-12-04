package refstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The delete pause switch (design: "Deletion safety"). The deleting jobs
// check it right before they delete anything and delete nothing while it
// is set. Only an operator sets and clears it (gsadmin storage
// pause-deletes, resume-deletes): after a Postgres restore, before
// pointing servers at a database whose rows may be wrong about the bucket.

// ErrDeletesPaused is returned by a deleting step that found deletes
// paused.
var ErrDeletesPaused = errors.New("refstore: deletes are paused")

// DeletePause is the pause switch's state.
type DeletePause struct {
	Paused bool
	At     time.Time
	// By names who set it: an admin's handle.
	By     string
	Reason string
}

// DeletesPause reads the pause switch.
func (s *Store) DeletesPause(ctx context.Context) (DeletePause, error) {
	return readPause(ctx, s.pool.QueryRow(ctx,
		`SELECT deletes_paused_at, coalesce(deletes_paused_by, ''), coalesce(deletes_pause_reason, '') FROM storage_guard`))
}

func readPause(_ context.Context, row pgx.Row) (DeletePause, error) {
	var (
		p  DeletePause
		at *time.Time
	)
	if err := row.Scan(&at, &p.By, &p.Reason); err != nil {
		return DeletePause{}, fmt.Errorf("refstore: delete pause: %w", err)
	}
	if at != nil {
		p.Paused, p.At = true, *at
	} else {
		p.By, p.Reason = "", ""
	}
	return p, nil
}

// PauseDeletes sets the pause, by by for reason, unless it is set
// already, and returns the pause that stands.
func (s *Store) PauseDeletes(ctx context.Context, by, reason string) (DeletePause, error) {
	if by == "" || reason == "" {
		return DeletePause{}, errors.New("refstore: a pause needs who and why")
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE storage_guard SET deletes_paused_at = clock_timestamp(), deletes_paused_by = $1, deletes_pause_reason = $2
		 WHERE deletes_paused_at IS NULL`, by, reason); err != nil {
		return DeletePause{}, fmt.Errorf("refstore: pause deletes: %w", err)
	}
	return s.DeletesPause(ctx)
}

// ResumeDeletes clears the pause and returns the one it cleared (Paused
// false when none stood).
func (s *Store) ResumeDeletes(ctx context.Context) (DeletePause, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return DeletePause{}, fmt.Errorf("refstore: resume deletes: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	was, err := readPause(ctx, tx.QueryRow(ctx,
		`SELECT deletes_paused_at, coalesce(deletes_paused_by, ''), coalesce(deletes_pause_reason, '')
		 FROM storage_guard FOR UPDATE`))
	if err != nil {
		return DeletePause{}, err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE storage_guard SET deletes_paused_at = NULL, deletes_paused_by = NULL, deletes_pause_reason = NULL`); err != nil {
		return DeletePause{}, fmt.Errorf("refstore: resume deletes: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return DeletePause{}, fmt.Errorf("refstore: resume deletes: %w", err)
	}
	return was, nil
}

// refusePaused fails with ErrDeletesPaused while the pause stands, inside
// a deleting transaction.
func refusePaused(ctx context.Context, tx pgx.Tx) error {
	var paused bool
	if err := tx.QueryRow(ctx, `SELECT deletes_paused_at IS NOT NULL FROM storage_guard`).Scan(&paused); err != nil {
		return fmt.Errorf("refstore: delete pause: %w", err)
	}
	if paused {
		return ErrDeletesPaused
	}
	return nil
}
