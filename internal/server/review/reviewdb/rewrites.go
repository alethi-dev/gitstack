package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// History rewrites (store.RewriteAdmin): repo_rewrites and its two lists.

var _ store.RewriteAdmin = (*Conn)(nil)

// recordRewriteTimeout bounds RecordRewrite, which writes a row per commit
// of the repo's history.
const recordRewriteTimeout = 2 * time.Minute

// appliedRewrites is the condition on a rewrite w whose lists count.
const appliedRewrites = `w.state IN ('` + store.RewriteSwitched + `', '` + store.RewriteDone + `')`

// lockRepo takes key's review_repos row, creating it if need be, before a
// transaction writes any other row of the repo (the lock order in the
// package comment).
func lockRepo(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO review_repos (repo_id, cut_over, cut_over_at) VALUES ($1, true, now())
		 ON CONFLICT (repo_id) DO UPDATE SET repo_id = excluded.repo_id WHERE false`, key); err != nil {
		return fmt.Errorf("reviewdb: lock repo: %w", err)
	}
	return nil
}

func (db *DB) recordRewrite(ctx context.Context, key string, rw store.NewRewrite) error {
	ctx, cancel := context.WithTimeout(ctx, recordRewriteTimeout)
	defer cancel()
	pairs := make([][2]int, len(rw.Patchsets))
	for i, p := range rw.Patchsets {
		pairs[i] = [2]int{p.Review, p.Patchset}
	}
	var lists [3]string
	for i, v := range []any{rw.Refs, pairs, append([]string{}, rw.Stacks...)} {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("reviewdb: rewrite %s: %w", rw.ID, err)
		}
		lists[i] = string(b)
	}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := lockRepo(ctx, tx, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO repo_rewrites (id, repo_id, state, old_store, new_store, refs, patchsets, stacks, report, created_at, created_by, reason)
			 VALUES ($1, $2, $3, $4, $5, $6::text::jsonb, $7::text::jsonb, $8::text::jsonb, $9::text::jsonb, now(), $10, $11)`,
			rw.ID, key, store.RewriteVerified, rw.OldStore, rw.NewStore, lists[0], lists[1], lists[2], string(rw.Report), rw.CreatedBy, rw.Reason); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.ConstraintName == "repo_rewrites_one_waiting" {
				return store.ErrRewriteWaiting
			}
			return fmt.Errorf("reviewdb: record rewrite %s: %w", rw.ID, err)
		}
		olds := slices.Sorted(maps.Keys(rw.Commits))
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"repo_rewritten_commits"}, []string{"rewrite_id", "old_sha", "new_sha", "new_tree"},
			pgx.CopyFromSlice(len(olds), func(i int) ([]any, error) {
				to := rw.Commits[olds[i]]
				return []any{rw.ID, olds[i], to.SHA, to.Tree}, nil
			})); err != nil {
			return fmt.Errorf("reviewdb: record the commits of rewrite %s: %w", rw.ID, err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"repo_removed_blobs"}, []string{"rewrite_id", "blob_sha"},
			pgx.CopyFromSlice(len(rw.RemovedBlobs), func(i int) ([]any, error) {
				return []any{rw.ID, rw.RemovedBlobs[i]}, nil
			})); err != nil {
			return fmt.Errorf("reviewdb: record the files rewrite %s removes: %w", rw.ID, err)
		}
		return nil
	})
	return transient(err)
}

func (db *DB) cancelRewrite(ctx context.Context, key, id string) error {
	ctx, cancel := context.WithTimeout(ctx, db.applyTimeout)
	defer cancel()
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := lockRepo(ctx, tx, key); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE repo_rewrites SET state = $3 WHERE repo_id = $1 AND id = $2 AND state = $4`,
			key, id, store.RewriteCancelled, store.RewriteVerified)
		if err != nil {
			return fmt.Errorf("reviewdb: cancel rewrite %s: %w", id, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: %s", store.ErrNoRewrite, id)
		}
		for _, t := range []string{"repo_rewritten_commits", "repo_removed_blobs"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE rewrite_id = $1`, id); err != nil {
				return fmt.Errorf("reviewdb: cancel rewrite %s: %w", id, err)
			}
		}
		return nil
	})
	return transient(err)
}

func (db *DB) rewrites(ctx context.Context, key string) ([]store.Rewrite, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT id, state, old_store, new_store, refs, report, created_at, created_by, applied_at, coalesce(applied_by, ''), reason
		 FROM repo_rewrites WHERE repo_id = $1 ORDER BY created_at DESC, id DESC`, key)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: rewrites: %w", err))
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Rewrite, error) {
		var (
			rw      store.Rewrite
			refs    []byte
			applied *time.Time
		)
		if err := row.Scan(&rw.ID, &rw.State, &rw.OldStore, &rw.NewStore, &refs, &rw.Report, &rw.CreatedAt, &rw.CreatedBy,
			&applied, &rw.AppliedBy, &rw.Reason); err != nil {
			return rw, err
		}
		if applied != nil {
			rw.AppliedAt = *applied
		}
		return rw, json.Unmarshal(refs, &rw.Refs)
	})
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: rewrites: %w", err))
	}
	return out, nil
}

// rewrittenCommits walks shas through the repo's applied rewrites, oldest
// first. The order matters: a later rewrite may bring an old id back, and
// that id is then current.
func (db *DB) rewrittenCommits(ctx context.Context, key string, shas []string) (map[string]string, error) {
	out := map[string]string{}
	if len(shas) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	fail := func(err error) (map[string]string, error) {
		return nil, transient(fmt.Errorf("reviewdb: rewritten commits: %w", err))
	}
	rows, err := db.pool.Query(ctx,
		`SELECT w.id FROM repo_rewrites w WHERE w.repo_id = $1 AND `+appliedRewrites+` ORDER BY w.applied_at, w.id`, key)
	if err != nil {
		return fail(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fail(err)
	}
	now := make(map[string]string, len(shas))
	for _, sha := range shas {
		now[sha] = sha
	}
	for _, id := range ids {
		rows, err := db.pool.Query(ctx,
			`SELECT old_sha, new_sha FROM repo_rewritten_commits WHERE rewrite_id = $1 AND old_sha = ANY($2)`,
			id, slices.Collect(maps.Values(now)))
		if err != nil {
			return fail(err)
		}
		next := map[string]string{}
		var from, to string
		if _, err := pgx.ForEachRow(rows, []any{&from, &to}, func() error {
			next[from] = to
			return nil
		}); err != nil {
			return fail(err)
		}
		for sha, cur := range now {
			if to, ok := next[cur]; ok {
				now[sha] = to
			}
		}
	}
	for sha, cur := range now {
		if cur != sha {
			out[sha] = cur
		}
	}
	return out, nil
}

func (db *DB) removedBlobs(ctx context.Context, key string, shas []string) ([]string, error) {
	if len(shas) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT DISTINCT b.blob_sha FROM repo_rewrites w JOIN repo_removed_blobs b ON b.rewrite_id = w.id
		 WHERE w.repo_id = $1 AND `+appliedRewrites+` AND b.allowed_at IS NULL AND b.blob_sha = ANY($2)
		 ORDER BY 1`, key, shas)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: removed files: %w", err))
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: removed files: %w", err))
	}
	return out, nil
}

// RecordRewrite implements store.RewriteAdmin.
func (c *Conn) RecordRewrite(ctx context.Context, repo store.Repo, rw store.NewRewrite) error {
	key, db, err := c.keyed(repo)
	if err != nil {
		return err
	}
	return db.recordRewrite(ctx, key, rw)
}

// ApplyRewrite implements store.RewriteAdmin.
func (c *Conn) ApplyRewrite(ctx context.Context, tx refstore.Tx, repo store.Repo, a store.ApplyRewrite) error {
	key, err := c.keyOf(repo)
	if err != nil {
		return err
	}
	return applyRewrite(ctx, tx, key, a)
}

// CancelRewrite implements store.RewriteAdmin.
func (c *Conn) CancelRewrite(ctx context.Context, repo store.Repo, id string) error {
	key, db, err := c.keyed(repo)
	if err != nil {
		return err
	}
	return db.cancelRewrite(ctx, key, id)
}

// Rewrites implements store.RewriteAdmin.
func (c *Conn) Rewrites(ctx context.Context, repo store.Repo) ([]store.Rewrite, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.rewrites(ctx, key)
}

// RewrittenCommits implements store.RewriteAdmin.
func (c *Conn) RewrittenCommits(ctx context.Context, repo store.Repo, shas []string) (map[string]string, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.rewrittenCommits(ctx, key, shas)
}

// RemovedBlobs implements store.RewriteAdmin.
func (c *Conn) RemovedBlobs(ctx context.Context, repo store.Repo, shas []string) ([]string, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.removedBlobs(ctx, key, shas)
}
