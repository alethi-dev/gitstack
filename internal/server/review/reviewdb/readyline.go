package reviewdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// The stacks' ready lines (stack_ready_lines).

// ReadyLine implements store.Reader.
func (r reader) ReadyLine(ctx context.Context, branch string) (string, error) {
	if err := refs.ValidStackKey(branch); err != nil {
		return "", err
	}
	var num *int32
	err := r.q.QueryRow(ctx,
		`SELECT num FROM stack_ready_lines WHERE repo_id = $1 AND branch = $2`, r.repo, branch).Scan(&num)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && num == nil) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reviewdb: ready line of %s: %w", branch, err)
	}
	return reviewID(*num), nil
}

// ReadyLineLowered implements store.Reader.
func (r reader) ReadyLineLowered(ctx context.Context, branch string) (string, time.Time, error) {
	if err := refs.ValidStackKey(branch); err != nil {
		return "", time.Time{}, err
	}
	var (
		from *int32
		at   *time.Time
	)
	err := r.q.QueryRow(ctx,
		`SELECT lowered_from, lowered_at FROM stack_ready_lines WHERE repo_id = $1 AND branch = $2`, r.repo, branch).Scan(&from, &at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (from == nil || at == nil)) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("reviewdb: ready line move of %s: %w", branch, err)
	}
	return reviewID(*from), at.UTC(), nil
}

// ReadyLines implements store.Reader: one query.
func (r reader) ReadyLines(ctx context.Context) (map[string]string, error) {
	rows, err := r.q.Query(ctx, `SELECT branch, num FROM stack_ready_lines WHERE repo_id = $1 AND num IS NOT NULL`, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: ready lines: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var (
			branch string
			num    int32
		)
		if err := rows.Scan(&branch, &num); err != nil {
			return nil, fmt.Errorf("reviewdb: ready lines: %w", err)
		}
		out[branch] = reviewID(num)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: ready lines: %w", err)
	}
	return out, nil
}

// SetReadyLine implements store.Writer. A write that changes the line
// bumps the records version, in the same statement: the dashboard's facts
// cache is keyed by it, and the facts say which reviews are ready. Nothing
// waits on its answer, so it goes out with the unit's next statement or
// its commit, and a land that raises the line pays no round trip for it.
func (w *writer) SetReadyLine(ctx context.Context, branch, id, byULID string) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	wrap := func(err error) error { return fmt.Errorf("reviewdb: set ready line of %s: %w", branch, err) }
	const bump = `UPDATE review_repos SET records_version = records_version + 1
		 WHERE repo_id = $1 AND EXISTS (SELECT 1 FROM changed)`
	if id == "" {
		w.lock()
		w.later(`WITH changed AS (DELETE FROM stack_ready_lines WHERE repo_id = $1 AND branch = $2 RETURNING 1) `+bump,
			wrap, w.repo, branch)
		return nil
	}
	num, err := reviewNum(id)
	if err != nil {
		return err
	}
	var by *string
	if byULID != "" {
		by = &byULID
	}
	w.lock()
	w.later(`WITH changed AS (
		   INSERT INTO stack_ready_lines (repo_id, branch, num, updated_at, updated_by)
		   VALUES ($1, $2, $3, $4, $5)
		   ON CONFLICT (repo_id, branch) DO UPDATE
		     SET num = EXCLUDED.num, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by,
		         lowered_from = NULL, lowered_at = NULL
		     WHERE stack_ready_lines.num IS DISTINCT FROM EXCLUDED.num
		   RETURNING 1) `+bump,
		wrap, w.repo, branch, num, time.Now().UTC(), by)
	return nil
}

// NoteReadyLineLowered implements store.Writer. It is no change to what is
// ready, so it leaves the records version alone, and nothing waits on it.
func (w *writer) NoteReadyLineLowered(ctx context.Context, branch, from string) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	num, err := reviewNum(from)
	if err != nil {
		return err
	}
	w.lock()
	w.later(`INSERT INTO stack_ready_lines (repo_id, branch, num, updated_at, lowered_from, lowered_at)
		 VALUES ($1, $2, NULL, $4, $3, $4)
		 ON CONFLICT (repo_id, branch) DO UPDATE
		   SET lowered_from = EXCLUDED.lowered_from, lowered_at = EXCLUDED.lowered_at`,
		func(err error) error { return fmt.Errorf("reviewdb: note ready line move of %s: %w", branch, err) },
		w.repo, branch, num, time.Now().UTC())
	return nil
}
