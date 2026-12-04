-- name: AddSyncUsage :exec
-- Upsert-add: creates the (namespace, month, kind) bucket on first use and
-- adds to it thereafter. The add happens inside the database, so concurrent pushes
-- to one namespace cannot lose an increment to a read-modify-write race. That
-- matters more than it looks: pushes are metered by the hook-socket node and
-- mirror events by the HTTP node, so two writers on one bucket is the normal
-- steady state, not an edge case.
INSERT INTO sync_usage (namespace, month, kind, ops)
VALUES ($1, $2, $3, $4)
ON CONFLICT (namespace, month, kind) DO UPDATE SET ops = sync_usage.ops + excluded.ops;

-- name: GetSyncUsage :one
-- Total usage for one bucket across every kind, which is what the monthly
-- ceiling charges against. A primary-key prefix scan over at most one row per
-- kind. COALESCE, not sql.ErrNoRows: SUM over no rows is one NULL row, so a
-- namespace that has not synced this month reads as 0.
SELECT COALESCE(SUM(ops), 0)::bigint AS ops
FROM sync_usage WHERE namespace = $1 AND month = $2;

-- name: GetSyncUsageByKind :one
-- One kind's share of a bucket. The split read: push traffic is user-initiated
-- and throttleable, mirror traffic is neither, and the pre-flip decision needs
-- to see which is which. Same COALESCE reasoning as GetSyncUsage.
SELECT COALESCE(SUM(ops), 0)::bigint AS ops
FROM sync_usage WHERE namespace = $1 AND month = $2 AND kind = $3;

-- name: DeleteSyncUsageForNamespace :exec
-- Called on user deletion: sync_usage is namespace-keyed with no FK to users,
-- so without this a later claimant of the freed handle would inherit the
-- deleted account's spent quota. Keyed on namespace alone, so it drops every
-- month and every kind. Same reasoning as DeleteAccountPlan.
DELETE FROM sync_usage WHERE namespace = $1;
