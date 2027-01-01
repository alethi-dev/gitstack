package reviewdb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Applying a rewrite to the review data: every commit id in reviews,
// review_patchsets and the comment anchors of review_ops that the
// rewrite's map knows is replaced, in the transaction that moves the repo
// to its new store. review_ops is append-only everywhere else.
//
// An id the map does not know stays: it names a commit that did not
// change, or one the old history did not have either.

// rewriteUndo is what undoes the replacing: the rows about to change, as
// they are. $1 is the repo and $2 the rewrite.
const rewriteUndo = `UPDATE repo_rewrites SET undo = jsonb_build_object(
	'patchsets', (SELECT coalesce(jsonb_agg(jsonb_build_object('num', p.num, 'patchset', p.patchset,
			'tip_sha', p.tip_sha, 'tip_tree_sha', p.tip_tree_sha, 'base_sha', p.base_sha, 'base_tree_sha', p.base_tree_sha,
			'commit_shas', p.commit_shas, 'old_tip_sha', p.old_tip_sha, 'rewrite_id', p.rewrite_id)), '[]')
		FROM review_patchsets p WHERE p.repo_id = $1 AND EXISTS (SELECT 1 FROM repo_rewritten_commits m
			WHERE m.rewrite_id = $2 AND m.old_sha = ANY(p.tip_sha || p.base_sha || p.old_tip_sha || coalesce(p.commit_shas, '{}')))),
	'reviews', (SELECT coalesce(jsonb_agg(jsonb_build_object('num', r.num, 'landed_commit_sha', r.landed_commit_sha,
			'tip_sha', r.tip_sha, 'landed_base_sha', r.record->'landed_base_sha', 'rebase_onto_sha', r.record->'rebase_onto_sha')), '[]')
		FROM reviews r WHERE r.repo_id = $1 AND EXISTS (SELECT 1 FROM repo_rewritten_commits m
			WHERE m.rewrite_id = $2 AND m.old_sha IN (r.landed_commit_sha, r.tip_sha, r.record->>'landed_base_sha', r.record->>'rebase_onto_sha'))),
	'ops', (SELECT coalesce(jsonb_agg(jsonb_build_object('num', o.num, 'seq', o.seq, 'commit_sha', m.old_sha)), '[]')
		FROM review_ops o JOIN repo_rewritten_commits m ON m.rewrite_id = $2 AND m.old_sha = o.body#>>'{anchor,commit_sha}'
		WHERE o.repo_id = $1),
	'branches', (SELECT coalesce(jsonb_agg(jsonb_build_object('branch', b.branch, 'recorded_manifest', b.recorded_manifest,
			'recorded_body', b.recorded_body)), '[]')
		FROM review_branches b WHERE b.repo_id = $1 AND b.recorded_manifest IS NOT NULL
			AND b.branch IN (SELECT jsonb_array_elements_text(w.stacks) FROM repo_rewrites w WHERE w.id = $2)))
	WHERE id = $2`

// newID is the current id of the commit expr names.
func newID(expr string) string {
	return `coalesce((SELECT m.new_sha FROM repo_rewritten_commits m WHERE m.rewrite_id = $2 AND m.old_sha = ` + expr + `), ` + expr + `)`
}

// newTree is tree, or, when the commit expr names was replaced, the new
// commit's tree. An empty tree stays empty: the row never had one.
func newTree(expr, tree string) string {
	return `CASE WHEN ` + tree + ` = '' THEN '' ELSE coalesce((SELECT m.new_tree FROM repo_rewritten_commits m
		WHERE m.rewrite_id = $2 AND m.old_sha = ` + expr + `), ` + tree + `) END`
}

// newField is the record field name with its commit replaced; a record
// without it stays without it.
func newField(name string) string {
	return `CASE WHEN r.record ? '` + name + `' THEN jsonb_build_object('` + name + `', ` + newID(`(r.record->>'`+name+`')`) + `) ELSE '{}' END`
}

var rewritePatchsets = `UPDATE review_patchsets p SET
	tip_sha = ` + newID("p.tip_sha") + `, tip_tree_sha = ` + newTree("p.tip_sha", "p.tip_tree_sha") + `,
	base_sha = ` + newID("p.base_sha") + `, base_tree_sha = ` + newTree("p.base_sha", "p.base_tree_sha") + `,
	old_tip_sha = ` + newID("p.old_tip_sha") + `,
	commit_shas = CASE WHEN p.commit_shas IS NULL THEN NULL ELSE ARRAY(
		SELECT ` + newID("c.sha") + ` FROM unnest(p.commit_shas) WITH ORDINALITY AS c(sha, at) ORDER BY c.at) END,
	rewrite_id = CASE WHEN jsonb_build_array(p.num, p.patchset) IN
		(SELECT jsonb_array_elements(w.patchsets) FROM repo_rewrites w WHERE w.id = $2) THEN $2 ELSE p.rewrite_id END
	WHERE p.repo_id = $1`

var rewriteReviews = `UPDATE reviews r SET
	landed_commit_sha = ` + newID("r.landed_commit_sha") + `, tip_sha = ` + newID("r.tip_sha") + `,
	record = r.record || ` + newField("landed_base_sha") + ` || ` + newField("rebase_onto_sha") + `,
	version = (SELECT records_version FROM review_repos WHERE repo_id = $1)
	WHERE r.repo_id = $1 AND EXISTS (SELECT 1 FROM repo_rewritten_commits m WHERE m.rewrite_id = $2 AND (
		m.old_sha IN (r.landed_commit_sha, r.tip_sha, r.record->>'landed_base_sha', r.record->>'rebase_onto_sha')
		OR EXISTS (SELECT 1 FROM jsonb_to_recordset((SELECT w.undo->'patchsets' FROM repo_rewrites w WHERE w.id = $2)) AS u(num integer)
			WHERE u.num = r.num)))`

const rewriteOps = `UPDATE review_ops o SET body = jsonb_set(o.body, '{anchor,commit_sha}', to_jsonb(m.new_sha))
	FROM repo_rewritten_commits m
	WHERE o.repo_id = $1 AND m.rewrite_id = $2 AND m.old_sha = o.body#>>'{anchor,commit_sha}'`

const rewriteBranches = `UPDATE review_branches b SET recorded_manifest = NULL, recorded_body = NULL,
	catchup_failures = 0, catchup_error = NULL, failing_since = NULL
	WHERE b.repo_id = $1 AND b.branch IN (SELECT jsonb_array_elements_text(w.stacks) FROM repo_rewrites w WHERE w.id = $2)`

// rewriteLeft counts the rows that still name a replaced commit, by where.
// An id that is both an old and a new one is current, and does not count.
const rewriteLeft = `WITH gone AS MATERIALIZED (
		SELECT old_sha FROM repo_rewritten_commits WHERE rewrite_id = $2
		EXCEPT SELECT new_sha FROM repo_rewritten_commits WHERE rewrite_id = $2)
	SELECT (SELECT count(*) FROM review_patchsets p WHERE p.repo_id = $1 AND EXISTS (SELECT 1 FROM gone
			WHERE old_sha = ANY(p.tip_sha || p.base_sha || p.old_tip_sha || coalesce(p.commit_shas, '{}')))),
		(SELECT count(*) FROM reviews r WHERE r.repo_id = $1 AND EXISTS (SELECT 1 FROM gone
			WHERE old_sha IN (r.landed_commit_sha, r.tip_sha, r.record->>'landed_base_sha', r.record->>'rebase_onto_sha'))),
		(SELECT count(*) FROM review_ops o WHERE o.repo_id = $1 AND o.body#>>'{anchor,commit_sha}' IN (SELECT old_sha FROM gone))`

// applyRewrite is store.RewriteAdmin's ApplyRewrite for the rows of key.
func applyRewrite(ctx context.Context, tx pgx.Tx, key string, a store.ApplyRewrite) error {
	if err := lockRepo(ctx, tx, key); err != nil {
		return err
	}
	fail := func(what string, err error) error {
		return fmt.Errorf("reviewdb: apply rewrite %s: %s: %w", a.ID, what, err)
	}
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM repo_rewrites WHERE id = $2 AND repo_id = $1 FOR UPDATE`, key, a.ID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && state != store.RewriteVerified) {
		return fmt.Errorf("%w: %s", store.ErrNoRewrite, a.ID)
	}
	if err != nil {
		return fail("read it", err)
	}
	var landing bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM land_journals WHERE repo_id = $1)`, key).Scan(&landing); err != nil {
		return fail("read the land journals", err)
	}
	if landing {
		return store.ErrLandUnfinished
	}
	if _, err := tx.Exec(ctx, `UPDATE review_repos SET records_version = records_version + 1 WHERE repo_id = $1`, key); err != nil {
		return fail("bump the records version", err)
	}
	for _, step := range []struct{ what, sql string }{
		{"save the values it replaces", rewriteUndo},
		{"patchsets", rewritePatchsets},
		{"reviews", rewriteReviews},
		{"comments", rewriteOps},
		{"finished stacks", rewriteBranches},
	} {
		args := []any{key, a.ID}
		if _, err := tx.Exec(ctx, step.sql, args...); err != nil {
			return fail(step.what, err)
		}
	}
	var patchsets, reviews, comments int
	if err := tx.QueryRow(ctx, rewriteLeft, key, a.ID).Scan(&patchsets, &reviews, &comments); err != nil {
		return fail("check for old commits", err)
	}
	if patchsets+reviews+comments > 0 {
		return fail("check for old commits", fmt.Errorf("%d patchsets, %d reviews and %d comments still name one", patchsets, reviews, comments))
	}
	// The records and the new store were computed apart. They must agree.
	names := slices.Collect(maps.Keys(a.Refs))
	targets := make([]string, len(names))
	for i, name := range names {
		targets[i] = a.Refs[name]
	}
	var astray int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM review_patchsets p JOIN unnest($2::text[], $3::text[]) AS r(name, target)
			ON r.name = 'refs/gitstack/reviews/R' || p.num || '/patchsets/' || p.patchset
		 WHERE p.repo_id = $1 AND r.target <> p.tip_sha`,
		key, names, targets).Scan(&astray); err != nil {
		return fail("check the patchsets", err)
	}
	if astray > 0 {
		return fail("check the patchsets", fmt.Errorf("%d are not where the new history has them", astray))
	}
	if _, err := tx.Exec(ctx,
		`UPDATE repo_rewrites SET state = $3, applied_at = clock_timestamp(), applied_by = $4,
		        reason = CASE WHEN $5 = '' THEN reason ELSE $5 END, delete_now = $6
		 WHERE repo_id = $1 AND id = $2`, key, a.ID, store.RewriteSwitched, a.By, a.Reason, a.DeleteNow); err != nil {
		return fail("mark it switched", err)
	}
	return nil
}
