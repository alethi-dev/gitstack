package reviewdb

// PlantRecordStatement stores a body ($4) as review $2's record in repo $1
// at version $3, with none of a save's checks, the way migration 00003
// split the records it found: the columns from the body's fields, its
// patchsets as rows when they are a list of them, and the body itself as
// the record, less the fields and patchsets it moved. A body whose patchsets are not a list keeps
// them, so it fails to load as it would have. It is for the tests that
// plant a record written before a check it fails existed (reviewdbtest's
// PlantRecord); nothing in the server runs it.
const PlantRecordStatement = `WITH b AS (SELECT $4::text::jsonb AS body),
	rec AS (
		INSERT INTO reviews (repo_id, num, version, record, status, branch, base_branch, landed_commit_sha,
		                     author_ulid, title, created, tip_sha, patchset, pushed, updated)
		SELECT $1, $2, $3,
		       body - 'status' - 'branch_name' - 'base_branch' - 'landed_commit_sha' - 'author_ulid'
		            - 'title' - 'created_at'
		            - CASE WHEN jsonb_typeof(body->'patchsets') = 'array' THEN 'patchsets' ELSE '' END,
		       body->>'status', body->>'branch_name', body->>'base_branch', body->>'landed_commit_sha',
		       coalesce(body->>'author_ulid', ''), coalesce(body->>'title', ''), coalesce(body->>'created_at', ''),
		       CASE WHEN jsonb_typeof(body->'patchsets') = 'array' THEN body->'patchsets'->-1->>'tip_sha' END,
		       CASE WHEN jsonb_typeof(body->'patchsets'->-1->'num') = 'number'
		            THEN (body->'patchsets'->-1->>'num')::numeric::integer END,
		       CASE WHEN jsonb_typeof(body->'patchsets') = 'array' THEN body->'patchsets'->-1->>'created_at' END,
		       now()
		FROM b
		ON CONFLICT (repo_id, num) DO UPDATE SET version = excluded.version, record = excluded.record,
		    status = excluded.status, branch = excluded.branch, base_branch = excluded.base_branch,
		    landed_commit_sha = excluded.landed_commit_sha, author_ulid = excluded.author_ulid,
		    title = excluded.title, created = excluded.created, tip_sha = excluded.tip_sha,
		    patchset = excluded.patchset, pushed = excluded.pushed
		RETURNING num
	),
	p AS (
		SELECT p.* FROM b, jsonb_to_recordset(CASE WHEN jsonb_typeof(b.body->'patchsets') = 'array'
		                                           THEN b.body->'patchsets' ELSE '[]' END) AS p(num integer,
		     kind text, tip_sha text, tip_tree_sha text, base_sha text, base_tree_sha text, commit_shas text[],
		     old_tip_sha text, predecessor text, branch_push_id text, created_at text, pushed_by_ulid text,
		     pushed_by_github_id bigint, pushed_by_agent boolean)
	),
	gone AS (
		DELETE FROM review_patchsets d
		WHERE d.repo_id = $1 AND d.num = $2 AND d.patchset NOT IN (SELECT p.num FROM p)
	)
	INSERT INTO review_patchsets (repo_id, num, patchset, kind, tip_sha, tip_tree_sha, base_sha, base_tree_sha,
	                              commit_shas, old_tip_sha, predecessor, branch_push_id, created, pushed_by_ulid,
	                              pushed_by_github_id, pushed_by_agent)
	SELECT $1, $2, p.num, coalesce(p.kind, ''), coalesce(p.tip_sha, ''), coalesce(p.tip_tree_sha, ''),
	       coalesce(p.base_sha, ''), coalesce(p.base_tree_sha, ''), p.commit_shas, coalesce(p.old_tip_sha, ''),
	       coalesce(p.predecessor, ''), coalesce(p.branch_push_id, ''), coalesce(p.created_at, ''),
	       coalesce(p.pushed_by_ulid, ''), coalesce(p.pushed_by_github_id, 0), coalesce(p.pushed_by_agent, false)
	FROM p, rec
	ON CONFLICT (repo_id, num, patchset) DO UPDATE SET kind = excluded.kind, tip_sha = excluded.tip_sha,
	    tip_tree_sha = excluded.tip_tree_sha, base_sha = excluded.base_sha, base_tree_sha = excluded.base_tree_sha,
	    commit_shas = excluded.commit_shas, old_tip_sha = excluded.old_tip_sha, predecessor = excluded.predecessor,
	    branch_push_id = excluded.branch_push_id, created = excluded.created, pushed_by_ulid = excluded.pushed_by_ulid,
	    pushed_by_github_id = excluded.pushed_by_github_id, pushed_by_agent = excluded.pushed_by_agent`
