package reviewdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Stack descriptions, the counters, land journals and CI requests.

// LoadBranchDescription implements store.Reader.
func (r reader) LoadBranchDescription(ctx context.Context, branch string) (*store.BranchDescription, string, error) {
	if err := refs.ValidStackKey(branch); err != nil {
		return nil, "", err
	}
	var (
		d  = store.BranchDescription{Branch: branch}
		at time.Time
		by *string
		v  int64
	)
	err := r.q.QueryRow(ctx,
		`SELECT description, updated_at, updated_by, version FROM stack_descriptions
		 WHERE repo_id = $1 AND branch = $2`, r.repo, branch).Scan(&d.Description, &at, &by, &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", store.ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("reviewdb: load description of %s: %w", branch, err)
	}
	d.UpdatedAt = at.UTC().Format(time.RFC3339Nano)
	if by != nil {
		d.UpdatedBy = *by
	}
	return &d, version(v), nil
}

// BranchDescriptions implements store.Reader: one query.
func (r reader) BranchDescriptions(ctx context.Context) (map[string]*store.BranchDescription, error) {
	rows, err := r.q.Query(ctx,
		`SELECT branch, description, updated_at, updated_by FROM stack_descriptions WHERE repo_id = $1`, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: descriptions: %w", err)
	}
	defer rows.Close()
	out := map[string]*store.BranchDescription{}
	for rows.Next() {
		var (
			d  store.BranchDescription
			at time.Time
			by *string
		)
		if err := rows.Scan(&d.Branch, &d.Description, &at, &by); err != nil {
			return nil, fmt.Errorf("reviewdb: descriptions: %w", err)
		}
		d.UpdatedAt = at.UTC().Format(time.RFC3339Nano)
		if by != nil {
			d.UpdatedBy = *by
		}
		out[d.Branch] = &d
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: descriptions: %w", err)
	}
	return out, nil
}

// SaveBranchDescription implements store.Writer. UpdatedAt must be an
// RFC 3339 time; it comes back in UTC.
func (w *writer) SaveBranchDescription(ctx context.Context, d *store.BranchDescription, oldVersion string) (string, error) {
	if d == nil {
		return "", errors.New("reviewstore: nil branch description")
	}
	if err := refs.ValidStackKey(d.Branch); err != nil {
		return "", err
	}
	if d.Description == "" {
		return "", errors.New("reviewstore: empty description (use DeleteBranchDescription to clear)")
	}
	if err := ops.CheckString("description", d.Description); err != nil {
		return "", err
	}
	at, err := time.Parse(time.RFC3339Nano, d.UpdatedAt)
	if err != nil {
		return "", fmt.Errorf("reviewdb: description updated_at: %w", err)
	}
	var by *string
	if d.UpdatedBy != "" {
		by = &d.UpdatedBy
	}
	var old int64
	if oldVersion != "" {
		var ok bool
		if old, ok = parseVersion(oldVersion); !ok {
			return "", store.ErrContention
		}
	}
	v, err := w.nextVersion(ctx)
	if err != nil {
		return "", err
	}
	var affected int64
	if oldVersion == "" {
		tag, err := w.q.Exec(ctx,
			`INSERT INTO stack_descriptions (repo_id, branch, version, description, updated_at, updated_by)
			 VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (repo_id, branch) DO NOTHING`,
			w.repo, d.Branch, v, d.Description, at, by)
		if err != nil {
			return "", fmt.Errorf("reviewdb: save description of %s: %w", d.Branch, err)
		}
		affected = tag.RowsAffected()
	} else {
		tag, err := w.q.Exec(ctx,
			`UPDATE stack_descriptions SET version = $3, description = $4, updated_at = $5, updated_by = $6
			 WHERE repo_id = $1 AND branch = $2 AND version = $7`,
			w.repo, d.Branch, v, d.Description, at, by, old)
		if err != nil {
			return "", fmt.Errorf("reviewdb: save description of %s: %w", d.Branch, err)
		}
		affected = tag.RowsAffected()
	}
	if affected == 0 {
		return "", store.ErrContention
	}
	return version(v), nil
}

// DeleteBranchDescription implements store.Writer.
func (w *writer) DeleteBranchDescription(ctx context.Context, branch string) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	w.lock()
	tag, err := w.q.Exec(ctx,
		`DELETE FROM stack_descriptions WHERE repo_id = $1 AND branch = $2`, w.repo, branch)
	if err != nil {
		return fmt.Errorf("reviewdb: delete description of %s: %w", branch, err)
	}
	if tag.RowsAffected() > 0 {
		if _, err := w.nextVersion(ctx); err != nil {
			return err
		}
	}
	return nil
}

// AllocateReviewID implements store.Writer. The number is past the counter
// and past every review the repo has a record of: the counters only ever go
// up (nothing here sets or lowers one), and a counter that fell behind its
// records (a restore, an import that did not raise it) still cannot hand
// out a number a record holds. The import (step 12 of the review data
// design) raises the counter past what git issued.
func (w *writer) AllocateReviewID(ctx context.Context) (int, error) {
	return w.allocate(ctx, "next_review",
		`GREATEST(next_review, coalesce((SELECT max(num) FROM reviews WHERE repo_id = $1), 0)) + 1`)
}

// NextReviewID implements store.Reader: what AllocateReviewID hands out
// next, past the counter and past every record.
func (r reader) NextReviewID(ctx context.Context) (int, error) {
	var n int64
	err := r.q.QueryRow(ctx,
		`SELECT GREATEST(
		   coalesce((SELECT next_review FROM review_repos WHERE repo_id = $1), 0),
		   coalesce((SELECT max(num) FROM reviews WHERE repo_id = $1), 0)) + 1`, r.repo).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("reviewdb: next review id: %w", err)
	}
	return int(n), nil
}

// AllocatePushID implements store.Writer.
func (w *writer) AllocatePushID(ctx context.Context) (int, error) {
	return w.allocate(ctx, "next_push", `next_push + 1`)
}

// allocate sets the review_repos counter column to next (both constants,
// never input; next may read the repo id as $1) and returns its new value.
func (w *writer) allocate(ctx context.Context, column, next string) (int, error) {
	w.lock()
	var n int64
	err := w.q.QueryRow(ctx,
		`UPDATE review_repos SET `+column+` = `+next+` WHERE repo_id = $1 RETURNING `+column, w.repo).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("reviewdb: allocate %s: %w", column, err)
	}
	return int(n), nil
}

// WriteLandJournal implements store.Writer. The body must be JSON, as
// every journal is.
func (w *writer) WriteLandJournal(ctx context.Context, id string, body []byte) error {
	if id == "" {
		return errors.New("reviewdb: land journal has no id")
	}
	w.lock()
	// It goes out with the unit's next statement or its commit; a journal
	// with the id fails there, as the primary key refuses it.
	w.later(`INSERT INTO land_journals (repo_id, ulid, body, created) VALUES ($1, $2, $3::text::jsonb, now())`,
		func(err error) error {
			if isUniqueViolation(err) {
				return fmt.Errorf("reviewdb: land journal %s already exists", id)
			}
			return fmt.Errorf("reviewdb: write land journal %s: %w", id, err)
		},
		w.repo, id, string(body))
	return nil
}

// LandJournals implements store.Reader, in id order.
func (r reader) LandJournals(ctx context.Context) ([]string, error) {
	rows, err := r.q.Query(ctx,
		`SELECT ulid FROM land_journals WHERE repo_id = $1 ORDER BY ulid COLLATE "C"`, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: land journals: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reviewdb: land journals: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return ids, nil
}

// LandJournal implements store.Reader. ErrNotFound (wrapped) when there is
// no such journal.
func (r reader) LandJournal(ctx context.Context, id string) ([]byte, error) {
	var body []byte
	err := r.q.QueryRow(ctx,
		`SELECT body FROM land_journals WHERE repo_id = $1 AND ulid = $2`, r.repo, id).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: land journal %s", store.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("reviewdb: land journal %s: %w", id, err)
	}
	return body, nil
}

// DeleteLandJournal implements store.Writer. Deleting an absent journal is
// not an error. The delete goes out with the unit's next statement or its
// commit.
func (w *writer) DeleteLandJournal(ctx context.Context, id string) error {
	w.lock()
	w.later(`DELETE FROM land_journals WHERE repo_id = $1 AND ulid = $2`,
		func(err error) error { return fmt.Errorf("reviewdb: delete land journal %s: %w", id, err) },
		w.repo, id)
	return nil
}

// CIRequest implements store.Reader.
func (r reader) CIRequest(ctx context.Context, id string) (string, error) {
	num, err := reviewNum(id)
	if errors.Is(err, errNoSuchReview) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var tip string
	err = r.q.QueryRow(ctx,
		`SELECT tip_sha FROM ci_requests WHERE repo_id = $1 AND num = $2`, r.repo, num).Scan(&tip)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reviewdb: CI request %s: %w", id, err)
	}
	return tip, nil
}

// CIRequests implements store.Reader.
func (r reader) CIRequests(ctx context.Context) (map[string]string, error) {
	rows, err := r.q.Query(ctx, `SELECT num, tip_sha FROM ci_requests WHERE repo_id = $1`, r.repo)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: CI requests: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var (
			num int32
			tip string
		)
		if err := rows.Scan(&num, &tip); err != nil {
			return nil, fmt.Errorf("reviewdb: CI requests: %w", err)
		}
		out[reviewID(num)] = tip
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: CI requests: %w", err)
	}
	return out, nil
}

// SetCIRequest implements store.Writer: an insert when prevTip is "", an
// update compared on the tip otherwise. ErrContention when the recorded
// tip is not prevTip.
func (w *writer) SetCIRequest(ctx context.Context, id, tip, prevTip string) error {
	num, err := reviewNum(id)
	if err != nil {
		return err
	}
	if !store.ValidSHA(tip) {
		return fmt.Errorf("reviewdb: CI request %s: %q is not a full object id", id, tip)
	}
	w.lock()
	var q string
	args := []any{w.repo, num, tip}
	if prevTip == "" {
		q = `INSERT INTO ci_requests (repo_id, num, tip_sha, requested) VALUES ($1, $2, $3, now())
		     ON CONFLICT (repo_id, num) DO NOTHING`
	} else {
		q = `UPDATE ci_requests SET tip_sha = $3, requested = now()
		     WHERE repo_id = $1 AND num = $2 AND tip_sha = $4`
		args = append(args, prevTip)
	}
	tag, err := w.q.Exec(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("reviewdb: CI request %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: CI request %s is not at %q", store.ErrContention, id, prevTip)
	}
	return nil
}

// DropCIRequest implements store.Writer: a compare and delete on the tip.
// An error when the request is gone or is for another tip.
func (w *writer) DropCIRequest(ctx context.Context, id, tip string) error {
	num, err := reviewNum(id)
	if err != nil {
		return err
	}
	w.lock()
	tag, err := w.q.Exec(ctx,
		`DELETE FROM ci_requests WHERE repo_id = $1 AND num = $2 AND tip_sha = $3`, w.repo, num, tip)
	if err != nil {
		return fmt.Errorf("reviewdb: drop CI request %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: no CI request for %s at %s", store.ErrContention, id, tip)
	}
	return nil
}
