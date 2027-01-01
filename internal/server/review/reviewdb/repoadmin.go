package reviewdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A repo's review_repos row as a whole (store.RepoAdmin): its counters
// and the delete of every row the repo has.

// repoState reads key's review_repos row; a repo with none reads as a
// zero state.
func (db *DB) repoState(ctx context.Context, key string) (store.RepoState, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	var (
		st           store.RepoState
		review, push int64
	)
	err := db.pool.QueryRow(ctx,
		`SELECT next_review, next_push FROM review_repos WHERE repo_id = $1`, key).
		Scan(&review, &push)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.RepoState{}, nil
	}
	if err != nil {
		return store.RepoState{}, transient(fmt.Errorf("reviewdb: repo state: %w", err))
	}
	st.NextReview, st.NextPush = int(review), int(push)
	return st, nil
}

// deleteRepo deletes every row of key, in one transaction.
func (db *DB) deleteRepo(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, db.applyTimeout)
	defer cancel()
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`SELECT 1 FROM review_repos WHERE repo_id = $1 FOR UPDATE`, key); err != nil {
			return fmt.Errorf("reviewdb: lock repo: %w", err)
		}
		for _, t := range []string{"repo_rewritten_commits", "repo_removed_blobs"} {
			if _, err := tx.Exec(ctx,
				`DELETE FROM `+t+` WHERE rewrite_id IN (SELECT id FROM repo_rewrites WHERE repo_id = $1)`, key); err != nil {
				return fmt.Errorf("reviewdb: delete the repo's %s: %w", t, err)
			}
		}
		for _, t := range []string{"repo_rewrites", "review_ops", "review_summaries", "review_lgtms",
			"reviews", "review_patchsets", "review_reviewers", "stack_descriptions", "stack_ready_lines", "stack_reviewers", "land_journals",
			"review_pushes", "review_branches", "review_repos"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE repo_id = $1`, key); err != nil {
				return fmt.Errorf("reviewdb: delete the repo's %s: %w", t, err)
			}
		}
		return nil
	})
	return transient(err)
}

// raiseCounters raises key's counters to at least review and push.
func (db *DB) raiseCounters(ctx context.Context, key string, review, push int) error {
	ctx, cancel := context.WithTimeout(ctx, db.applyTimeout)
	defer cancel()
	_, err := db.pool.Exec(ctx,
		`INSERT INTO review_repos (repo_id, cut_over, cut_over_at, next_review, next_push) VALUES ($1, true, now(), $2, $3)
		 ON CONFLICT (repo_id) DO UPDATE
		   SET next_review = GREATEST(review_repos.next_review, EXCLUDED.next_review),
		       next_push = GREATEST(review_repos.next_push, EXCLUDED.next_push)`,
		key, int64(review), int64(push))
	if err != nil {
		return transient(fmt.Errorf("reviewdb: raise counters: %w", err))
	}
	return nil
}

// renameRecords stamps qual into the repo field of every record of key
// that holds another name, in one transaction that moves the repo's
// records_version first: the records it changed take the new version, as
// a save gives them, so a reader holding an older one reads again. A repo
// with no review_repos row has no records, and nothing changes.
func (db *DB) renameRecords(ctx context.Context, key, qual string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, db.applyTimeout)
	defer cancel()
	n := 0
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var v int64
		err := tx.QueryRow(ctx,
			`UPDATE review_repos SET records_version = records_version + 1 WHERE repo_id = $1 RETURNING records_version`,
			key).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reviewdb: bump records version: %w", err)
		}
		tag, err := tx.Exec(ctx,
			`UPDATE reviews SET record = jsonb_set(record, '{repo}', to_jsonb($2::text)), version = $3
			 WHERE repo_id = $1 AND record->>'repo' IS DISTINCT FROM $2`,
			key, qual, v)
		if err != nil {
			return fmt.Errorf("reviewdb: stamp the repo's new name: %w", err)
		}
		n = int(tag.RowsAffected())
		return nil
	})
	return n, transient(err)
}

// recordsVersions reads the records_version of each repo key has a row
// for, in one query.
func (db *DB) recordsVersions(ctx context.Context, keys []string) (map[string]int64, error) {
	out := make(map[string]int64, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx, `SELECT repo_id, records_version FROM review_repos WHERE repo_id = ANY($1)`, keys)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: records versions: %w", err))
	}
	var (
		key string
		v   int64
	)
	if _, err := pgx.ForEachRow(rows, []any{&key, &v}, func() error {
		out[key] = v
		return nil
	}); err != nil {
		return nil, transient(fmt.Errorf("reviewdb: records versions: %w", err))
	}
	return out, nil
}
