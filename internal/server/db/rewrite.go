package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// A history rewrite (docs/design/2026-12-26-rewrite-landed-history.md)
// moves a repo in one transaction, which the storage core opens on this
// same database. These are the app tables' part of it, in SQL of their own
// since that transaction is pgx's and not database/sql's.

// ErrRevertUnfinished is CommitRewrite refusing a repo that the server is
// taking a broken land out of: it is still reading the commits by id.
var ErrRevertUnfinished = errors.New("db: an automatic revert has not finished")

// CommitRewrite refuses the rewrite of a repo with an automatic revert
// under way, and writes audit on tx, so the record cannot be lost. With
// recovered the revert does not stop it: the repo is offline until the
// rewrite is applied again, so the revert could never finish.
func CommitRewrite(ctx context.Context, tx pgx.Tx, repoID string, audit InsertAdminAuditParams, recovered bool) error {
	var open int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM land_reds l JOIN repos r ON r.namespace = l.namespace AND r.name = l.name
		 WHERE r.id = $1 AND l.state IN ('retrying', 'searching', 'reverting')`, repoID).Scan(&open); err != nil {
		return fmt.Errorf("db: rewrite: read the open reverts: %w", err)
	}
	if open > 0 && !recovered {
		return ErrRevertUnfinished
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO admin_audit (id, actor_ulid, action, target_type, target_id, args, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		audit.ID, audit.ActorUlid, audit.Action, audit.TargetType, audit.TargetID, audit.Args, audit.CreatedAt); err != nil {
		return fmt.Errorf("db: rewrite: write the audit record: %w", err)
	}
	return nil
}

// UpdateRewritten carries the app's tables over to a repo's new history:
// commits maps each removed commit to its replacement, and files are the
// paths whose content changed (nil when there were too many to list, which
// counts every path). Running it again changes nothing.
//
// What a table says about a removed commit stays, since pages reach it
// through the map. Only text that may quote a changed file goes.
func UpdateRewritten(ctx context.Context, sqlDB *sql.DB, repoID string, commits map[string]string, files []string) error {
	ids, err := json.Marshal(commits)
	if err != nil {
		return err
	}
	paths, err := json.Marshal(files)
	if err != nil {
		return err
	}
	all := files == nil
	return Tx(ctx, sqlDB, func(q *Queries) error {
		for _, s := range []struct {
			what, sql string
			args      []any
		}{
			{"the server's commits",
				`UPDATE server_commits c SET sha = m.value FROM json_each_text($2::text::json) m
				 WHERE c.repo_id = $1 AND c.sha = m.key`,
				[]any{repoID, string(ids)}},
			{"the checks' findings",
				`UPDATE check_results c SET findings_json = (
				    SELECT coalesce(json_agg(f ORDER BY n), '[]')::text
				    FROM json_array_elements(c.findings_json::json) WITH ORDINALITY AS e(f, n)
				    WHERE NOT $4 AND coalesce(f->>'path', '') <> ''
				      AND f->>'path' NOT IN (SELECT json_array_elements_text(CASE WHEN $4 THEN '[]' ELSE $3::text END::json)))
				 WHERE c.repo_id = $1 AND c.findings_json LIKE '[{%'
				   AND c.commit_sha IN (SELECT json_object_keys($2::text::json))`,
				[]any{repoID, string(ids), string(paths), all}},
			{"the policy errors",
				`UPDATE push_evaluations SET error_line = ''
				 WHERE repo_id = $1 AND error_line <> '' AND (sha IN (SELECT json_object_keys($2::text::json))
				    OR commit_sha IN (SELECT json_object_keys($2::text::json)))`,
				[]any{repoID, string(ids)}},
			{"GitHub's diff excerpts",
				`UPDATE gh_pr_review_comments g SET diff_hunk = '' FROM repos r
				 WHERE r.id = $1 AND g.namespace = r.namespace AND g.name = r.name AND g.diff_hunk <> ''`,
				[]any{repoID}},
		} {
			if _, err := q.db.ExecContext(ctx, s.sql, s.args...); err != nil {
				return fmt.Errorf("db: rewrite: %s: %w", s.what, err)
			}
		}
		return nil
	})
}
