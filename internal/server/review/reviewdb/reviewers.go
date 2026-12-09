package reviewdb

import (
	"context"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The stacks' reviewer lists (stack_reviewers), and the read of who
// approves an author's reviews.

// StackReviewers implements store.Reader.
func (r reader) StackReviewers(ctx context.Context, branch string) ([]store.StackReviewer, error) {
	if err := refs.ValidStackKey(branch); err != nil {
		return nil, err
	}
	rows, err := r.q.Query(ctx,
		`SELECT reviewer_key, added_by, added_at FROM stack_reviewers
		 WHERE repo_id = $1 AND branch = $2 ORDER BY added_at, reviewer_key`, r.repo, branch)
	if err != nil {
		return nil, fmt.Errorf("reviewdb: stack reviewers of %s: %w", branch, err)
	}
	defer rows.Close()
	var out []store.StackReviewer
	for rows.Next() {
		var (
			e  store.StackReviewer
			by *string
		)
		if err := rows.Scan(&e.Key, &by, &e.AddedAt); err != nil {
			return nil, fmt.Errorf("reviewdb: stack reviewers of %s: %w", branch, err)
		}
		if by != nil {
			e.AddedBy = *by
		}
		e.AddedAt = e.AddedAt.UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewdb: stack reviewers of %s: %w", branch, err)
	}
	return out, nil
}

// FrequentReviewers implements store.Reader: one query, the author's
// reviews by reviews_by_author and their LGTMs by review_lgtms' key.
func (r reader) FrequentReviewers(ctx context.Context, authorULID string, n int) (store.FrequentReviewers, error) {
	out := store.FrequentReviewers{LGTMs: map[string]int{}}
	if authorULID == "" || n <= 0 {
		return out, nil
	}
	rows, err := r.q.Query(ctx,
		`WITH recent AS (
		   SELECT num FROM reviews WHERE author_ulid = $2 AND repo_id = $1 ORDER BY num DESC LIMIT $3
		 )
		 SELECT (SELECT count(*) FROM recent), l.reviewer_ulid, count(l.num)
		 FROM recent LEFT JOIN review_lgtms l ON l.repo_id = $1 AND l.num = recent.num AND l.reviewer_ulid <> $2
		 GROUP BY l.reviewer_ulid`, r.repo, authorULID, n)
	if err != nil {
		return out, fmt.Errorf("reviewdb: frequent reviewers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			total, count int64
			reviewer     *string
		)
		if err := rows.Scan(&total, &reviewer, &count); err != nil {
			return out, fmt.Errorf("reviewdb: frequent reviewers: %w", err)
		}
		out.Reviews = int(total)
		if reviewer != nil {
			out.LGTMs[*reviewer] = int(count)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("reviewdb: frequent reviewers: %w", err)
	}
	return out, nil
}

// AddStackReviewer implements store.Writer. The list is read by the page
// and the record writes that follow it, never cached by the records
// version, so it bumps nothing.
func (w *writer) AddStackReviewer(ctx context.Context, branch, key, byULID string) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	if !store.ValidReviewerKey(key) {
		return fmt.Errorf("reviewdb: invalid reviewer key %q", key)
	}
	var by *string
	if byULID != "" {
		by = &byULID
	}
	w.lock()
	w.later(`INSERT INTO stack_reviewers (repo_id, branch, reviewer_key, added_by, added_at)
		 VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		func(err error) error { return fmt.Errorf("reviewdb: add stack reviewer of %s: %w", branch, err) },
		w.repo, branch, key, by, time.Now().UTC())
	return nil
}

// RemoveStackReviewer implements store.Writer.
func (w *writer) RemoveStackReviewer(ctx context.Context, branch, key string) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	w.lock()
	w.later(`DELETE FROM stack_reviewers WHERE repo_id = $1 AND branch = $2 AND reviewer_key = $3`,
		func(err error) error { return fmt.Errorf("reviewdb: remove stack reviewer of %s: %w", branch, err) },
		w.repo, branch, key)
	return nil
}

// DeleteStackReviewers implements store.Writer.
func (w *writer) DeleteStackReviewers(ctx context.Context, branch string) error {
	if err := refs.ValidStackKey(branch); err != nil {
		return err
	}
	w.lock()
	w.later(`DELETE FROM stack_reviewers WHERE repo_id = $1 AND branch = $2`,
		func(err error) error { return fmt.Errorf("reviewdb: delete stack reviewers of %s: %w", branch, err) },
		w.repo, branch)
	return nil
}
