-- GitStack's own issue tracker (connect/gitstackissues). Comments here
-- stay ASCII: sqlc miscounts query offsets after a multibyte character.

-- name: EnsureRepoGitStackTracker :exec
-- The GitStack issue tracker of a new repo: answers to "I", holds no
-- secrets. A repo that has one keeps it as it is.
INSERT INTO integrations (id, repo_id, kind, job, settings_json, secrets_sealed, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), 'gitstack', 'issues', '{"prefixes":"I"}', ''::bytea, sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (repo_id) WHERE kind = 'gitstack' AND job = 'issues' DO NOTHING;

-- name: InsertGitStackIssue :one
-- Files an issue under the repo's next number, raising the counter in the
-- same statement so two creates never share a number.
WITH n AS (
    UPDATE repos SET issue_counter = issue_counter + 1 WHERE id = sqlc.arg(repo_id) RETURNING issue_counter
)
INSERT INTO issues (repo_id, number, title, body, author_id, created_at, updated_at)
SELECT sqlc.arg(repo_id), n.issue_counter, sqlc.arg(title), sqlc.arg(body), sqlc.arg(author_id), sqlc.arg(now), sqlc.arg(now)
FROM n
RETURNING *;

-- name: GetGitStackIssue :one
SELECT * FROM issues WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number);

-- name: ListGitStackIssues :many
-- One page of a repo's issues, newest update first. An empty state is
-- both; an empty title or label matches every issue; author_id and
-- assignee_id (account ULIDs, '' for any) keep an author's issues and an
-- assignee's, unassigned the issues no one is on; only_numbers keeps the
-- issues numbers names. comments counts the comments not deleted.
SELECT i.*,
       (SELECT count(*) FROM issue_comments c
        WHERE c.repo_id = i.repo_id AND c.number = i.number AND NOT c.deleted)::bigint AS comments
FROM issues i
WHERE i.repo_id = sqlc.arg(repo_id)
  AND (sqlc.arg(state)::text = '' OR i.state = sqlc.arg(state)::text)
  AND (sqlc.arg(title)::text = '' OR position(lower(sqlc.arg(title)::text) in lower(i.title)) > 0)
  AND (sqlc.arg(label)::text = '' OR EXISTS (
        SELECT 1 FROM issue_label_assignments a
        WHERE a.repo_id = i.repo_id AND a.number = i.number AND lower(a.name) = lower(sqlc.arg(label)::text)))
  AND (sqlc.arg(author_id)::text = '' OR i.author_id = sqlc.arg(author_id)::text)
  AND (sqlc.arg(assignee_id)::text = '' OR EXISTS (
        SELECT 1 FROM issue_assignees x
        WHERE x.repo_id = i.repo_id AND x.number = i.number AND x.user_id = sqlc.arg(assignee_id)::text))
  AND (NOT sqlc.arg(unassigned)::boolean OR NOT EXISTS (
        SELECT 1 FROM issue_assignees x WHERE x.repo_id = i.repo_id AND x.number = i.number))
  AND (NOT sqlc.arg(only_numbers)::boolean
       OR i.number::text = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(numbers)::json))))
ORDER BY i.updated_at DESC, i.number DESC
LIMIT sqlc.arg(max_rows) OFFSET sqlc.arg(skip);

-- name: CountGitStackIssues :one
-- How many of a repo's issues the filters of ListGitStackIssues match, by
-- state.
SELECT count(*) FILTER (WHERE i.state = 'open')::bigint AS open,
       count(*) FILTER (WHERE i.state = 'closed')::bigint AS closed
FROM issues i
WHERE i.repo_id = sqlc.arg(repo_id)
  AND (sqlc.arg(title)::text = '' OR position(lower(sqlc.arg(title)::text) in lower(i.title)) > 0)
  AND (sqlc.arg(label)::text = '' OR EXISTS (
        SELECT 1 FROM issue_label_assignments a
        WHERE a.repo_id = i.repo_id AND a.number = i.number AND lower(a.name) = lower(sqlc.arg(label)::text)))
  AND (sqlc.arg(author_id)::text = '' OR i.author_id = sqlc.arg(author_id)::text)
  AND (sqlc.arg(assignee_id)::text = '' OR EXISTS (
        SELECT 1 FROM issue_assignees x
        WHERE x.repo_id = i.repo_id AND x.number = i.number AND x.user_id = sqlc.arg(assignee_id)::text))
  AND (NOT sqlc.arg(unassigned)::boolean OR NOT EXISTS (
        SELECT 1 FROM issue_assignees x WHERE x.repo_id = i.repo_id AND x.number = i.number))
  AND (NOT sqlc.arg(only_numbers)::boolean
       OR i.number::text = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(numbers)::json))));

-- name: UpdateGitStackIssueText :execrows
UPDATE issues SET title = sqlc.arg(title), body = sqlc.arg(body), updated_at = sqlc.arg(now)
WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number);

-- name: SetGitStackIssueState :execrows
-- Closes or reopens an issue. A reopen clears what the close recorded;
-- duplicate_of is set only by a close as a duplicate.
UPDATE issues SET state = sqlc.arg(state), state_reason = sqlc.arg(state_reason),
    closed_at = sqlc.arg(closed_at), closed_by = sqlc.arg(closed_by), closed_by_branch = sqlc.arg(closed_by_branch),
    duplicate_of = sqlc.arg(duplicate_of), updated_at = sqlc.arg(now)
WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number);

-- name: TouchGitStackIssue :exec
UPDATE issues SET updated_at = sqlc.arg(now) WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number);

-- name: InsertGitStackIssueComment :exec
INSERT INTO issue_comments (id, repo_id, number, author_id, body, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(number), sqlc.arg(author_id), sqlc.arg(body), sqlc.arg(now), sqlc.arg(now));

-- name: UpdateGitStackIssueComment :execrows
UPDATE issue_comments SET body = sqlc.arg(body), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND NOT deleted;

-- name: DeleteGitStackIssueComment :execrows
-- Hides a comment: it leaves the issue's page and its count, and stays
-- in the table.
UPDATE issue_comments SET deleted = true, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND NOT deleted;

-- name: ListGitStackIssueComments :many
-- An issue's comments not deleted, oldest first.
SELECT * FROM issue_comments
WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND NOT deleted
ORDER BY created_at ASC, id ASC;

-- name: EnsureIssueLabel :exec
-- A repo's label, made with color the first time it is used.
INSERT INTO issue_labels (repo_id, name, color) VALUES (sqlc.arg(repo_id), sqlc.arg(name), sqlc.arg(color))
ON CONFLICT (repo_id, name) DO NOTHING;

-- name: SetIssueLabelColor :execrows
-- A repo's label takes a new color (six hex digits, no "#").
UPDATE issue_labels SET color = sqlc.arg(color) WHERE repo_id = sqlc.arg(repo_id) AND name = sqlc.arg(name);

-- name: ListRepoIssueLabels :many
SELECT * FROM issue_labels WHERE repo_id = $1 ORDER BY lower(name) ASC;

-- name: AddIssueLabel :execrows
INSERT INTO issue_label_assignments (repo_id, number, name) VALUES (sqlc.arg(repo_id), sqlc.arg(number), sqlc.arg(name))
ON CONFLICT DO NOTHING;

-- name: RemoveIssueLabel :execrows
DELETE FROM issue_label_assignments
WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND name = sqlc.arg(name);

-- name: ListIssueLabelsFor :many
-- The labels the issues numbers names carry, with their colors.
SELECT a.number, a.name, l.color
FROM issue_label_assignments a JOIN issue_labels l ON l.repo_id = a.repo_id AND l.name = a.name
WHERE a.repo_id = sqlc.arg(repo_id)
  AND a.number::text = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(numbers)::json)))
ORDER BY a.number ASC, lower(a.name) ASC;

-- name: AddIssueAssignee :execrows
INSERT INTO issue_assignees (repo_id, number, user_id) VALUES (sqlc.arg(repo_id), sqlc.arg(number), sqlc.arg(user_id))
ON CONFLICT DO NOTHING;

-- name: RemoveIssueAssignee :execrows
DELETE FROM issue_assignees
WHERE repo_id = sqlc.arg(repo_id) AND number = sqlc.arg(number) AND user_id = sqlc.arg(user_id);

-- name: ListIssueAssigneesFor :many
SELECT number, user_id FROM issue_assignees
WHERE repo_id = sqlc.arg(repo_id)
  AND number::text = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(numbers)::json)))
ORDER BY number ASC, user_id ASC;

-- name: ListAssignedOpenIssues :many
-- The open GitStack issues an account is assigned, newest update first,
-- on repos whose GitStack issues are on, with that tracker's row.
SELECT i.repo_id, g.id AS integration_id, g.settings_json, i.number, i.title, i.updated_at
FROM issues i
JOIN issue_assignees a ON a.repo_id = i.repo_id AND a.number = i.number
JOIN integrations g ON g.repo_id = i.repo_id AND g.kind = 'gitstack' AND g.job = 'issues' AND g.status <> 'off'
WHERE a.user_id = sqlc.arg(user_id) AND i.state = 'open'
ORDER BY i.updated_at DESC, i.number DESC
LIMIT sqlc.arg(max_rows);
