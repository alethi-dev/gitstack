-- The server's errors by the hour (migration 00016_error_counts.sql).

-- name: AddErrorCount :exec
-- Adds n errors of a kind (and job, for job_error) to an hour's count.
INSERT INTO error_counts (hour, kind, name, count)
VALUES (sqlc.arg(hour)::timestamptz, sqlc.arg(kind), sqlc.arg(name), sqlc.arg(n)::bigint)
ON CONFLICT (hour, kind, name) DO UPDATE SET count = error_counts.count + excluded.count;

-- name: DeleteErrorCountsBefore :execrows
-- Deletes the hours before the given one.
DELETE FROM error_counts WHERE hour < sqlc.arg(before)::timestamptz;

-- name: SumErrorCountsSince :many
-- Each kind's (and job's) errors from the given hour on.
SELECT kind, name, SUM(count)::bigint AS errors
FROM error_counts
WHERE hour >= sqlc.arg(since)::timestamptz
GROUP BY kind, name
ORDER BY kind, name;
