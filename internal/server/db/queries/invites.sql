-- Timestamps are RFC3339 UTC strings, so lexicographic comparison against
-- sqlc.arg(now) is chronological. Status transitions are guarded in SQL
-- (WHERE status = ...) so concurrent redemptions or revokes race safely:
-- exactly one UPDATE wins and the loser sees zero rows.

-- name: InsertInvite :exec
INSERT INTO invites (ulid, inviter_ulid, email, token_hash, status, created_at, expires_at)
VALUES ($1, $2, $3, $4, 'pending', $5, $6);

-- name: GetInviteByULID :one
SELECT * FROM invites WHERE ulid = $1;

-- name: GetInviteByTokenHash :one
SELECT * FROM invites WHERE token_hash = $1;

-- name: ListInvitesByInviter :many
SELECT * FROM invites WHERE inviter_ulid = $1 ORDER BY created_at DESC, ulid DESC;

-- Quota accounting: accepted invites and still-live pending invites consume
-- a slot; revoked and expired ones refund it.
-- name: CountActiveInvites :one
SELECT COUNT(*) FROM invites
WHERE inviter_ulid = sqlc.arg(inviter_ulid)
  AND (status = 'accepted' OR (status = 'pending' AND expires_at > sqlc.arg(now)));

-- Duplicate-pending guard: counts the inviter's still-live pending invites
-- for one email, so Create can refuse a second pending invite for the same
-- address. Case-insensitive on the email (the service already lowercases on
-- write, LOWER on both sides keeps historical rows covered) and scoped with
-- the same not-expired predicate as CountActiveInvites, so revoked, expired,
-- and accepted rows never block. Link-only invites (empty email) and
-- free-form label rows are exempt in the service and never reach this query.
-- name: CountPendingInvitesForEmail :one
SELECT COUNT(*) FROM invites
WHERE inviter_ulid = sqlc.arg(inviter_ulid)
  AND status = 'pending'
  AND expires_at > sqlc.arg(now)
  AND LOWER(email) = LOWER(sqlc.arg(email));

-- Lazy expiry sweep for one inviter, run before quota checks and listings.
-- name: ExpireInvitesByInviter :execrows
UPDATE invites SET status = 'expired'
WHERE inviter_ulid = sqlc.arg(inviter_ulid) AND status = 'pending' AND expires_at <= sqlc.arg(now);

-- Single-use claim: flips exactly one pending, unexpired invite to accepted.
-- Zero rows means the token is unknown, already used, revoked, or expired,
-- or its inviter's account is disabled: a disabled account admits no one,
-- and its invites stay pending, so enabling it again brings them back.
-- name: ClaimInvite :execrows
UPDATE invites SET status = 'accepted', redeemed_at = sqlc.arg(now)
WHERE token_hash = sqlc.arg(token_hash) AND status = 'pending' AND expires_at > sqlc.arg(now)
  AND NOT EXISTS (SELECT 1 FROM users u WHERE u.ulid = invites.inviter_ulid AND u.disabled);

-- InviterDisabled reports whether the account ulid is disabled, for the
-- invite landing's check (Peek), which ClaimInvite makes in its UPDATE.
-- name: InviterDisabled :one
SELECT EXISTS (SELECT 1 FROM users WHERE ulid = $1 AND disabled);

-- CountInviteEmailsSince counts the invite emails the inviter sent after
-- since (invite_email_sends), revoked invites' included.
-- name: CountInviteEmailsSince :one
SELECT COUNT(*) FROM invite_email_sends
WHERE inviter_ulid = sqlc.arg(inviter_ulid) AND sent_at > sqlc.arg(since);

-- name: InsertInviteEmailSend :exec
INSERT INTO invite_email_sends (inviter_ulid, invite_ulid, sent_at) VALUES ($1, $2, $3);

-- PruneInviteEmailSends drops the inviter's sends at or before before,
-- which no longer count.
-- name: PruneInviteEmailSends :exec
DELETE FROM invite_email_sends
WHERE inviter_ulid = sqlc.arg(inviter_ulid) AND sent_at <= sqlc.arg(before);

-- name: SetInviteRedeemedBy :execrows
UPDATE invites SET redeemed_by = $1 WHERE ulid = $2;

-- Reverts a just-claimed invite when user provisioning failed after the
-- claim, so the slot is not burned by a redemption that admitted nobody.
-- name: ReleaseInvite :execrows
UPDATE invites SET status = 'pending', redeemed_at = '', redeemed_by = ''
WHERE ulid = $1 AND status = 'accepted' AND redeemed_by = '';

-- name: RevokeInvite :execrows
UPDATE invites SET status = 'revoked'
WHERE ulid = $1 AND inviter_ulid = $2 AND status = 'pending';

-- Email delivery state (#171). Values are the reserved set from migration
-- 00016: none | pending | sent | failed. Unconditional by ULID: the send
-- path writes 'pending' synchronously before firing the async send, and the
-- send's done callback is the only other writer, so last write wins.
-- name: SetInviteDeliveryStatus :execrows
UPDATE invites SET delivery_status = $1, delivery_error = $2 WHERE ulid = $3;

-- Token rotation for re-send (#171). Only the token's hash is stored, so a
-- re-send cannot reuse the original link: it mints a fresh token and
-- repoints the row at its hash, killing the old link the moment this
-- commits. Guarded like RevokeInvite (own live pending invites only) plus
-- an expiry check so lapsed invites cannot be re-sent. The row keeps its
-- quota slot and its original expires_at. Rotation exists only for
-- re-send, so it is also gated on delivery_status: 'sent' means delivered
-- and 'pending' means a send is in flight, both refuse; 'none' covers
-- email-bearing rows created while the email client was dormant. Rows
-- without an email address on record never rotate: there is nothing to
-- re-send, and rotation would silently kill the link the inviter already
-- shared. SQL cannot tell an address from a free-form label, so that gate
-- lives in the service (invites.IsEmail, checked before this UPDATE); the
-- email != '' predicate stays as defense for the link-only (empty) case.
-- The email column is NOT NULL with an empty-string default, so the
-- comparison is safe.
-- name: RotateInviteToken :execrows
UPDATE invites SET token_hash = sqlc.arg(token_hash)
WHERE ulid = sqlc.arg(ulid) AND inviter_ulid = sqlc.arg(inviter_ulid)
  AND status = 'pending' AND expires_at > sqlc.arg(now)
  AND delivery_status IN ('failed', 'none')
  AND email != '';

-- Invite stats (#172). Direct counts come straight off the invites table:
-- sent is every invite ever issued, accepted only the redeemed ones
-- (pending, revoked, and expired rows are excluded by the status filter).
-- Two scalar queries instead of one FILTER/CASE aggregate keeps sqlc's
-- type inference on plain COUNT(*) -> int64.
-- name: CountInvitesByInviter :one
SELECT COUNT(*) FROM invites WHERE inviter_ulid = $1;

-- name: CountAcceptedInvitesByInviter :one
SELECT COUNT(*) FROM invites WHERE inviter_ulid = $1 AND status = 'accepted';

-- Transitive descendant count (#172): every account in the root's invite
-- subtree at any depth (direct invitees included). The walk is over
-- users.invited_by, which is set exactly once at provisioning time, so a
-- users row in the subtree IS an accepted (provisioned) account -- pending,
-- revoked, and expired invites never created a row and are excluded by
-- construction. The forest is acyclic (an inviter always exists before the
-- account they admit), but the CTE uses UNION rather than UNION ALL
-- defensively: dedup on the ulid column guarantees termination even if a
-- corrupted invited_by edge ever formed a cycle. Callers must never pass an
-- empty root_ulid -- invited_by is '' for non-invited accounts, so '' would
-- seed the walk with every organic account (guarded in the service).
-- name: CountInviteDescendants :one
WITH RECURSIVE descendants(ulid) AS (
    SELECT u.ulid FROM users u WHERE u.invited_by = sqlc.arg(root_ulid)
    UNION
    SELECT u.ulid FROM users u JOIN descendants d ON u.invited_by = d.ulid
)
SELECT COUNT(*) FROM descendants;

-- Startup-only sweep (#171): a 'pending' delivery row can only outlive its
-- send goroutine via process death, so at startup every 'pending' row is
-- provably dead and flips to 'failed'. Calling this while sends are in
-- flight would falsely fail them.
-- name: FailInterruptedInviteDeliveries :execrows
UPDATE invites SET delivery_status = 'failed', delivery_error = 'delivery interrupted by a server restart'
WHERE delivery_status = 'pending';
