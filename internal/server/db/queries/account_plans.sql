-- name: GetAccountPlan :one
SELECT namespace, tier, updated_at, managed_by FROM account_plans WHERE namespace = $1;

-- name: UpsertAccountPlan :exec
INSERT INTO account_plans (namespace, tier, updated_at, managed_by)
VALUES ($1, $2, $3, $4)
ON CONFLICT (namespace) DO UPDATE SET tier = excluded.tier, updated_at = excluded.updated_at, managed_by = excluded.managed_by;

-- name: ListAccountPlans :many
SELECT namespace, tier, updated_at, managed_by FROM account_plans ORDER BY namespace;

-- name: DeleteAccountPlan :exec
-- Called on user deletion: account_plans is namespace-keyed with no FK to
-- users, so without this a later claimant of the freed handle would inherit
-- the deleted account's tier.
DELETE FROM account_plans WHERE namespace = $1;

-- name: DeleteManualAccountPlan :execrows
-- Hands a staff-managed namespace back to self-serve (gsadmin plan clear).
-- The managed_by guard keeps it from ever removing a Stripe-managed row: a
-- paying namespace would read free until the next webhook or reconcile.
DELETE FROM account_plans WHERE namespace = $1 AND managed_by = 'manual';
