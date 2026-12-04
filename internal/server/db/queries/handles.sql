-- The handles table holds every user and org handle, so the two cannot
-- collide (migration 00046). Writers pair each statement with the row change
-- in one transaction.

-- ClaimHandle takes handle for kind ('user' or 'org'). A handle already taken
-- by either kind is a primary key violation.
-- name: ClaimHandle :exec
INSERT INTO handles (handle, kind) VALUES ($1, $2);

-- ReleaseHandle frees handle when it is held by kind.
-- name: ReleaseHandle :exec
DELETE FROM handles WHERE handle = $1 AND kind = $2;
