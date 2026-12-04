-- name: TakeJobLease :one
-- Takes the job's lease for holder, or renews it when holder has it; a
-- lease another holder has and has not let expire is left alone, and then
-- no row returns.
INSERT INTO job_leases (name, holder, expires_at)
VALUES (sqlc.arg(name), sqlc.arg(holder), now() + sqlc.arg(ttl_ms)::bigint * interval '1 millisecond')
ON CONFLICT (name) DO UPDATE SET holder = excluded.holder, expires_at = excluded.expires_at
WHERE job_leases.holder = excluded.holder OR job_leases.expires_at <= now()
RETURNING holder;

-- name: ReleaseJobLease :exec
DELETE FROM job_leases WHERE name = $1 AND holder = $2;
