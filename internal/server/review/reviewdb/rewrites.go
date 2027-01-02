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

// forgotten is repo $1's rewrite $2, when it was cancelled or undone.
const forgotten = `SELECT id FROM repo_rewrites WHERE repo_id = $1 AND id = $2 AND state IN ('` + store.RewriteCancelled + `', '` + store.RewriteUndone + `')`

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
		// A recovery records one again that is not in force under its id.
		for _, q := range []string{
			`DELETE FROM repo_rewritten_commits WHERE rewrite_id IN (` + forgotten + `)`,
			`DELETE FROM repo_removed_blobs WHERE rewrite_id IN (` + forgotten + `)`,
			`DELETE FROM repo_rewrites WHERE id IN (` + forgotten + `)`,
		} {
			if _, err := tx.Exec(ctx, q, key, rw.ID); err != nil {
				return fmt.Errorf("reviewdb: record rewrite %s: %w", rw.ID, err)
			}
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
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"repo_removed_blobs"}, []string{"rewrite_id", "blob_sha", "path"},
			pgx.CopyFromSlice(len(rw.RemovedBlobs), func(i int) ([]any, error) {
				sha := rw.RemovedBlobs[i]
				var path any // null when it is not known
				if p := rw.RemovedPaths[sha]; p != "" {
					path = p
				}
				return []any{rw.ID, sha, path}, nil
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

const rewriteColumns = `id, state, old_store, new_store, refs, report, steps, delete_now, created_at, created_by,
	applied_at, coalesce(applied_by, ''), reason, coalesce(undo->'refs', '{}'), undone_at, coalesce(undone_by, '')`

// scanRewrite reads rewriteColumns, and then into more.
func scanRewrite(row pgx.Row, more ...any) (store.Rewrite, error) {
	var (
		rw              store.Rewrite
		applied, undone *time.Time
	)
	err := row.Scan(append([]any{&rw.ID, &rw.State, &rw.OldStore, &rw.NewStore, &rw.Refs, &rw.Report, &rw.Steps, &rw.DeleteNow,
		&rw.CreatedAt, &rw.CreatedBy, &applied, &rw.AppliedBy, &rw.Reason, &rw.NewRefs, &undone, &rw.UndoneBy}, more...)...)
	if applied != nil {
		rw.AppliedAt = *applied
	}
	if undone != nil {
		rw.UndoneAt = *undone
	}
	return rw, err
}

func (db *DB) loadRewrite(ctx context.Context, key, id string) (store.NewRewrite, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	var (
		out   store.NewRewrite
		pairs [][2]int
	)
	fail := func(err error) (store.NewRewrite, error) {
		return store.NewRewrite{}, transient(fmt.Errorf("reviewdb: load rewrite %s: %w", id, err))
	}
	rw, err := scanRewrite(db.pool.QueryRow(ctx,
		`SELECT `+rewriteColumns+`, patchsets, stacks FROM repo_rewrites WHERE repo_id = $1 AND id = $2`, key, id), &pairs, &out.Stacks)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("%w: %s", store.ErrNoRewrite, id)
	}
	if err != nil {
		return fail(err)
	}
	out.Rewrite, out.Commits = rw, map[string]store.NewCommit{}
	for _, p := range pairs {
		out.Patchsets = append(out.Patchsets, store.PatchsetKey{Review: p[0], Patchset: p[1]})
	}
	rows, err := db.pool.Query(ctx, `SELECT old_sha, new_sha, new_tree FROM repo_rewritten_commits WHERE rewrite_id = $1`, id)
	if err != nil {
		return fail(err)
	}
	var old string
	var to store.NewCommit
	if _, err := pgx.ForEachRow(rows, []any{&old, &to.SHA, &to.Tree}, func() error {
		out.Commits[old] = to
		return nil
	}); err != nil {
		return fail(err)
	}
	if rows, err = db.pool.Query(ctx, `SELECT blob_sha, COALESCE(path, '') FROM repo_removed_blobs WHERE rewrite_id = $1 ORDER BY 1`, id); err != nil {
		return fail(err)
	}
	var sha, path string
	if _, err := pgx.ForEachRow(rows, []any{&sha, &path}, func() error {
		out.RemovedBlobs = append(out.RemovedBlobs, sha)
		if path != "" {
			if out.RemovedPaths == nil {
				out.RemovedPaths = map[string]string{}
			}
			out.RemovedPaths[sha] = path
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	return out, nil
}

// OpenRewrites implements store.RewriteAdmin.
func (c *Conn) OpenRewrites(ctx context.Context) ([]store.OpenRewrite, error) {
	db, err := c.DB()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT repo_id, id, state, created_at FROM repo_rewrites WHERE state IN ('verified', 'switched', 'undoing') ORDER BY created_at, id`)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: open rewrites: %w", err))
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.OpenRewrite])
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: open rewrites: %w", err))
	}
	return out, nil
}

func (db *DB) setRewriteStep(ctx context.Context, key, id, name string, step json.RawMessage, last bool) error {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	tag, err := db.pool.Exec(ctx,
		`UPDATE repo_rewrites SET
		        steps = CASE WHEN steps#>ARRAY[$3::text, 'done_at'] IS NULL THEN steps || jsonb_build_object($3::text, $4::text::jsonb) ELSE steps END,
		        state = CASE WHEN NOT $5 THEN state WHEN state = 'undoing' THEN 'undone' ELSE 'done' END
		 WHERE repo_id = $1 AND id = $2 AND state IN ('switched', 'undoing')`, key, id, name, string(step), last)
	if err != nil {
		return transient(fmt.Errorf("reviewdb: step %s of rewrite %s: %w", name, id, err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", store.ErrNoRewrite, id)
	}
	return nil
}

func (db *DB) commentsOn(ctx context.Context, key string, files []string, limit int) ([]store.FileComment, int, error) {
	if len(files) == 0 {
		return nil, 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT 'R' || o.num, o.body->>'comment_id', o.body#>>'{anchor,file}', count(*) OVER ()
		 FROM review_ops o
		 WHERE o.repo_id = $1 AND o.kind = 'comment_created' AND o.body#>>'{anchor,file}' = ANY($2)
		   AND NOT EXISTS (SELECT 1 FROM review_ops d WHERE d.repo_id = $1 AND d.num = o.num AND d.kind = 'comment_deleted'
		                   AND d.author_ulid = o.author_ulid AND d.body->>'comment_id' = o.body->>'comment_id')
		 ORDER BY o.num, o.seq LIMIT $3`, key, files, limit)
	if err != nil {
		return nil, 0, transient(fmt.Errorf("reviewdb: comments on files: %w", err))
	}
	var (
		out   []store.FileComment
		c     store.FileComment
		total int
	)
	if _, err := pgx.ForEachRow(rows, []any{&c.ReviewID, &c.CommentID, &c.File, &total}, func() error {
		out = append(out, c)
		return nil
	}); err != nil {
		return nil, 0, transient(fmt.Errorf("reviewdb: comments on files: %w", err))
	}
	return out, total, nil
}

func (db *DB) rewrites(ctx context.Context, key string) ([]store.Rewrite, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT `+rewriteColumns+` FROM repo_rewrites WHERE repo_id = $1 ORDER BY created_at DESC, id DESC`, key)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: rewrites: %w", err))
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Rewrite, error) { return scanRewrite(row) })
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: rewrites: %w", err))
	}
	return out, nil
}

// rewrittenByPrefix searches a range of the primary key per rewrite: every
// id that starts with prefix sorts before prefix+"g", ids being hex.
func (db *DB) rewrittenByPrefix(ctx context.Context, key, prefix string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx,
		`SELECT DISTINCT c.old_sha FROM repo_rewrites w JOIN repo_rewritten_commits c ON c.rewrite_id = w.id
		 WHERE w.repo_id = $1 AND `+appliedRewrites+` AND c.old_sha >= $2 AND c.old_sha < $3 LIMIT 2`, key, prefix, prefix+"g")
	if err != nil {
		return "", transient(fmt.Errorf("reviewdb: rewritten commit: %w", err))
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", transient(fmt.Errorf("reviewdb: rewritten commit: %w", err))
	}
	if len(ids) != 1 {
		return "", nil
	}
	return ids[0], nil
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

// UndoRewrite implements store.RewriteAdmin.
func (c *Conn) UndoRewrite(ctx context.Context, tx refstore.Tx, repo store.Repo, u store.UndoRewrite) error {
	key, err := c.keyOf(repo)
	if err != nil {
		return err
	}
	return undoRewrite(ctx, tx, key, u)
}

// SaveDropped implements store.RewriteAdmin.
func (c *Conn) SaveDropped(ctx context.Context, repo store.Repo, rows json.RawMessage) error {
	key, db, err := c.keyed(repo)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, db.applyTimeout)
	defer cancel()
	if _, err := db.pool.Exec(ctx, `UPDATE repo_rewrites SET dropped = dropped || $2::text::jsonb
		 WHERE id = (SELECT w.id FROM repo_rewrites w WHERE w.repo_id = $1 AND `+appliedRewrites+` ORDER BY w.applied_at DESC LIMIT 1)`,
		key, string(rows)); err != nil {
		return transient(fmt.Errorf("reviewdb: keep the rows a repair deletes: %w", err))
	}
	return nil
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

// LoadRewrite implements store.RewriteAdmin.
func (c *Conn) LoadRewrite(ctx context.Context, repo store.Repo, id string) (store.NewRewrite, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return store.NewRewrite{}, err
	}
	return db.loadRewrite(ctx, key, id)
}

// SetRewriteStep implements store.RewriteAdmin.
func (c *Conn) SetRewriteStep(ctx context.Context, repo store.Repo, id, name string, step json.RawMessage, last bool) error {
	key, db, err := c.keyed(repo)
	if err != nil {
		return err
	}
	return db.setRewriteStep(ctx, key, id, name, step, last)
}

// CommentsOn implements store.RewriteAdmin.
func (c *Conn) CommentsOn(ctx context.Context, repo store.Repo, files []string, limit int) ([]store.FileComment, int, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, 0, err
	}
	return db.commentsOn(ctx, key, files, limit)
}

// RewrittenCommits implements store.RewriteAdmin.
func (c *Conn) RewrittenCommits(ctx context.Context, repo store.Repo, shas []string) (map[string]string, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.rewrittenCommits(ctx, key, shas)
}

// RewrittenByPrefix implements store.RewriteAdmin.
func (c *Conn) RewrittenByPrefix(ctx context.Context, repo store.Repo, prefix string) (string, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return "", err
	}
	return db.rewrittenByPrefix(ctx, key, prefix)
}

// RemovedBlobs implements store.RewriteAdmin.
func (c *Conn) RemovedBlobs(ctx context.Context, repo store.Repo, shas []string) ([]string, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.removedBlobs(ctx, key, shas)
}

// RemovedFiles implements store.RewriteAdmin.
func (c *Conn) RemovedFiles(ctx context.Context, repo store.Repo, shas []string) ([]store.RemovedFile, error) {
	key, db, err := c.keyed(repo)
	if err != nil || len(shas) == 0 {
		return nil, err
	}
	return db.removedFiles(ctx, `SELECT DISTINCT ON (b.blob_sha) `+removedFileColumns+`
		 WHERE w.repo_id = $1 AND `+appliedRewrites+` AND b.blob_sha = ANY($2)
		 ORDER BY b.blob_sha, w.applied_at DESC, w.id DESC`, key, shas)
}

// AllowedFiles implements store.RewriteAdmin.
func (c *Conn) AllowedFiles(ctx context.Context, repo store.Repo, id string) ([]store.RemovedFile, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return nil, err
	}
	return db.removedFiles(ctx, `SELECT `+removedFileColumns+`
		 WHERE w.repo_id = $1 AND `+appliedRewrites+` AND w.id = $2 AND b.allowed_at IS NOT NULL
		 ORDER BY b.allowed_at DESC, b.path, b.blob_sha`, key, id)
}

const removedFileColumns = `b.blob_sha, COALESCE(b.path, ''), w.id, b.allowed_at, COALESCE(b.allowed_by, '')
		 FROM repo_rewrites w JOIN repo_removed_blobs b ON b.rewrite_id = w.id`

func (db *DB) removedFiles(ctx context.Context, query string, args ...any) ([]store.RemovedFile, error) {
	ctx, cancel := context.WithTimeout(ctx, db.queryTimeout)
	defer cancel()
	rows, err := db.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: removed files: %w", err))
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.RemovedFile, error) {
		var f store.RemovedFile
		var at *time.Time
		err := row.Scan(&f.SHA, &f.Path, &f.RewriteID, &at, &f.AllowedBy)
		if at != nil {
			f.AllowedAt = *at
		}
		return f, err
	})
	if err != nil {
		return nil, transient(fmt.Errorf("reviewdb: removed files: %w", err))
	}
	return out, nil
}

// AllowBlobs implements store.RewriteAdmin.
func (c *Conn) AllowBlobs(ctx context.Context, repo store.Repo, shas []string, by string) (bool, error) {
	key, db, err := c.keyed(repo)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, db.applyTimeout)
	defer cancel()
	tag, err := db.pool.Exec(ctx, `UPDATE repo_removed_blobs b SET allowed_at = now(), allowed_by = $3
		 FROM repo_rewrites w WHERE w.id = b.rewrite_id AND w.repo_id = $1 AND `+appliedRewrites+` AND b.allowed_at IS NULL AND b.blob_sha = ANY($2)`,
		key, shas, by)
	if err != nil {
		return false, transient(fmt.Errorf("reviewdb: allow removed files: %w", err))
	}
	return tag.RowsAffected() > 0, nil
}
