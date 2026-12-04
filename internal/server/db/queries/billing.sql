-- name: GetBillingCustomer :one
SELECT namespace, stripe_customer_id, created_by_ulid, created_at
FROM billing_customers WHERE namespace = $1;

-- name: GetBillingCustomerByStripeID :one
SELECT namespace, stripe_customer_id, created_by_ulid, created_at
FROM billing_customers WHERE stripe_customer_id = $1;

-- name: UpsertBillingCustomer :exec
INSERT INTO billing_customers (namespace, stripe_customer_id, created_by_ulid, created_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (namespace) DO UPDATE SET stripe_customer_id = excluded.stripe_customer_id;

-- name: GetBillingSubscription :one
SELECT * FROM billing_subscriptions WHERE stripe_subscription_id = $1;

-- name: GetBillingSubscriptionByNamespace :one
-- A live row beats an ended one (canceled, incomplete_expired): a late event
-- for an old canceled subscription bumps its updated_at, and must not make
-- it the row grace and the billing pages read over the namespace's live
-- subscription. Among rows of the same kind the latest wins; tie-break on
-- stripe_subscription_id so same-second writes are deterministic.
SELECT * FROM billing_subscriptions WHERE namespace = $1
ORDER BY (status IN ('canceled', 'incomplete_expired')) ASC, updated_at DESC, stripe_subscription_id DESC
LIMIT 1;

-- name: ListBillingSubscriptions :many
SELECT * FROM billing_subscriptions ORDER BY namespace;

-- name: ListBillingSubscriptionsByNamespace :many
SELECT * FROM billing_subscriptions WHERE namespace = $1 ORDER BY stripe_subscription_id;

-- name: UpsertBillingSubscription :exec
-- An empty stripe_customer_id never overwrites a known one: a caller that
-- did not learn the customer must not erase it.
INSERT INTO billing_subscriptions
    (stripe_subscription_id, namespace, status, price_id, quantity, current_period_end, updated_at, stripe_customer_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (stripe_subscription_id) DO UPDATE SET
    namespace = excluded.namespace,
    status = excluded.status,
    price_id = excluded.price_id,
    quantity = excluded.quantity,
    current_period_end = excluded.current_period_end,
    updated_at = excluded.updated_at,
    stripe_customer_id = CASE WHEN excluded.stripe_customer_id != ''
        THEN excluded.stripe_customer_id ELSE billing_subscriptions.stripe_customer_id END;

-- name: UpdateBillingSubscriptionQuantity :exec
-- Seat-sync only: bumps quantity and updated_at without touching
-- status/price_id/current_period_end, so a concurrent webhook write
-- (including one this update itself triggers) is never clobbered.
UPDATE billing_subscriptions SET quantity = $1, updated_at = $2
WHERE stripe_subscription_id = $3;

-- name: SetBillingSubscriptionGrace :exec
-- Only sets grace when none is running, so retried payment failures do not
-- extend the window.
UPDATE billing_subscriptions SET grace_until = $1, updated_at = $2
WHERE stripe_subscription_id = $3 AND grace_until = '';

-- name: ClearBillingSubscriptionGrace :exec
UPDATE billing_subscriptions SET grace_until = '', updated_at = $1
WHERE stripe_subscription_id = $2;

-- name: ListBillingSubscriptionsGraceExpired :many
-- An expired grace marker stays on the row until invoice.paid clears it (it
-- is what keeps the subscription out of the pro-granting set), so ended
-- subscriptions are left out here: nothing about them is left to sweep.
SELECT * FROM billing_subscriptions
WHERE grace_until != '' AND grace_until < $1
  AND status NOT IN ('canceled', 'incomplete_expired');

-- name: ListBillingSubscriptionsInGrace :many
-- Live subscriptions whose grace window is still running at $1: the grace
-- notices' candidates.
SELECT * FROM billing_subscriptions
WHERE grace_until != '' AND grace_until >= $1
  AND status NOT IN ('canceled', 'incomplete_expired');

-- name: DeleteBillingSubscription :exec
DELETE FROM billing_subscriptions WHERE stripe_subscription_id = $1;

-- name: InsertBillingEvent :execrows
INSERT INTO billing_events (stripe_event_id, type, payload, received_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (stripe_event_id) DO NOTHING;

-- name: GetBillingEvent :one
SELECT * FROM billing_events WHERE stripe_event_id = $1;

-- name: MarkBillingEventProcessed :exec
UPDATE billing_events SET processed_at = $1, error = $2 WHERE stripe_event_id = $3;

-- name: MarkBillingEventFailedIfNotSucceeded :exec
-- Used only when marking a FAILURE outcome: skips the write if the row
-- already records a success (processed_at set, error empty), so a
-- slower concurrent duplicate delivery's failure can never clobber a
-- faster duplicate's already-recorded success. A success outcome always
-- goes through MarkBillingEventProcessed above, which may overwrite
-- unconditionally.
UPDATE billing_events SET processed_at = $1, error = $2
WHERE stripe_event_id = $3 AND NOT (processed_at != '' AND error = '');

-- name: ListRecentBillingEvents :many
SELECT * FROM billing_events ORDER BY received_at DESC LIMIT sqlc.arg('limit')::bigint;

-- name: GetBillingCheckoutSession :one
SELECT stripe_session_id FROM billing_checkout_sessions WHERE namespace = $1;

-- name: UpsertBillingCheckoutSession :exec
INSERT INTO billing_checkout_sessions (namespace, stripe_session_id, created_at)
VALUES ($1, $2, $3)
ON CONFLICT (namespace) DO UPDATE SET
    stripe_session_id = excluded.stripe_session_id,
    created_at = excluded.created_at;

-- name: ReplaceBillingCheckoutSessionIfMatch :exec
-- Compare-and-swap on the stored session: only rewrites the row while it
-- still names the session the caller swapped in, so a rollback never
-- clobbers a newer concurrent checkout.
UPDATE billing_checkout_sessions SET stripe_session_id = sqlc.arg(new_session_id)
WHERE namespace = sqlc.arg(namespace) AND stripe_session_id = sqlc.arg(old_session_id);

-- name: DeleteBillingCheckoutSessionIfMatch :exec
-- Clears the row only while it still names this session: a completion of a
-- superseded session must not forget the newer one.
DELETE FROM billing_checkout_sessions WHERE namespace = $1 AND stripe_session_id = $2;

-- name: DeleteBillingCustomer :exec
-- Account deletion: a freed handle's next claimant must not inherit the
-- deleted account's Stripe customer (its invoices, email and saved cards).
DELETE FROM billing_customers WHERE namespace = $1;

-- name: DeleteBillingSubscriptionsByNamespace :exec
DELETE FROM billing_subscriptions WHERE namespace = $1;

-- name: DeleteBillingCheckoutSession :exec
DELETE FROM billing_checkout_sessions WHERE namespace = $1;

-- name: GetNamespacePlanState :many
-- Everything the billing resolver reads for a namespace, in one read: one
-- row per source. kind user or org: the namespace is that account (a).
-- kind plan: its stored tier (a). kind customer: its Stripe customer (a).
-- kind sub: one subscription, its status (a), customer (b) and grace
-- deadline (c).
SELECT 'user'::text AS kind, users.handle AS a, ''::text AS b, ''::text AS c
FROM users WHERE users.handle = sqlc.arg(namespace)
UNION ALL
SELECT 'org'::text, org_namespaces.handle, ''::text, ''::text
FROM org_namespaces WHERE org_namespaces.handle = sqlc.arg(namespace)
UNION ALL
SELECT 'plan'::text, account_plans.tier, ''::text, ''::text
FROM account_plans WHERE account_plans.namespace = sqlc.arg(namespace)
UNION ALL
SELECT 'customer'::text, billing_customers.stripe_customer_id, ''::text, ''::text
FROM billing_customers WHERE billing_customers.namespace = sqlc.arg(namespace)
UNION ALL
SELECT 'sub'::text, billing_subscriptions.status, billing_subscriptions.stripe_customer_id, billing_subscriptions.grace_until
FROM billing_subscriptions WHERE billing_subscriptions.namespace = sqlc.arg(namespace);
