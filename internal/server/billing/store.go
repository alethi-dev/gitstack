// Package billing holds GitStack's Stripe billing data layer: customers,
// subscriptions, and webhook event bookkeeping. This package makes no
// Stripe API calls itself (see client.go, added by a sibling issue, for
// that) — it only reads and writes the local billing_* tables.
package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Store reads and writes billing_customers, billing_subscriptions, and
// billing_events. It never overwrites account_plans directly; callers layer
// plans.Store on top (see plans.ManagedStripe).
type Store struct {
	sqlDB *sql.DB // for the multi-statement swaps that must be one transaction
	q     *db.Queries
}

// NewStore wraps an app database handle. Pass the same *sql.DB the rest of the
// server uses.
func NewStore(sqlDB *sql.DB) *Store {
	return &Store{sqlDB: sqlDB, q: db.New(sqlDB)}
}

// Customer is a namespace's Stripe customer mapping.
type Customer struct {
	Namespace        string
	StripeCustomerID string
	CreatedByULID    string
}

// Subscription is a namespace's Stripe subscription state.
type Subscription struct {
	ID        string // Stripe subscription id
	Namespace string
	Status    string // Stripe subscription status, verbatim
	PriceID   string
	Quantity  int
	// CustomerID is the Stripe customer the subscription bills. "" on rows
	// written before it was recorded (migration 00024); those count as the
	// namespace's current customer's (see Applier.namespaceTier).
	CustomerID string

	CurrentPeriodEnd time.Time // zero when unknown
	GraceUntil       time.Time // zero when no grace window
}

// formatTime converts t to the stored representation: "" for the zero time,
// otherwise RFC3339 in UTC (see plans.Store.Set for the same convention).
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// parseTime converts a stored timestamp ("" for unset) back into a
// time.Time. A value that fails to parse (should never happen -- we only
// ever write what formatTime produces) is logged and falls back to the zero
// time rather than failing the whole row.
func parseTime(field, id, s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		log.Warn("billing: failed to parse stored timestamp", "field", field, "id", id, "raw", s, "err", err)
		return time.Time{}
	}
	return t
}

func customerFromRow(row db.BillingCustomer) Customer {
	return Customer{
		Namespace:        row.Namespace,
		StripeCustomerID: row.StripeCustomerID,
		CreatedByULID:    row.CreatedByULID,
	}
}

func subscriptionFromRow(row db.BillingSubscription) Subscription {
	return Subscription{
		ID:               row.StripeSubscriptionID,
		Namespace:        row.Namespace,
		Status:           row.Status,
		PriceID:          row.PriceID,
		Quantity:         int(row.Quantity),
		CustomerID:       row.StripeCustomerID,
		CurrentPeriodEnd: parseTime("current_period_end", row.StripeSubscriptionID, row.CurrentPeriodEnd),
		GraceUntil:       parseTime("grace_until", row.StripeSubscriptionID, row.GraceUntil),
	}
}

// CustomerByNamespace returns the namespace's Stripe customer, or nil, nil
// if none exists yet.
func (s *Store) CustomerByNamespace(ctx context.Context, ns string) (*Customer, error) {
	row, err := s.q.GetBillingCustomer(ctx, ns)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := customerFromRow(row)
	return &c, nil
}

// CustomerByStripeID returns the customer for a Stripe customer id, or nil,
// nil if none exists.
func (s *Store) CustomerByStripeID(ctx context.Context, id string) (*Customer, error) {
	row, err := s.q.GetBillingCustomerByStripeID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := customerFromRow(row)
	return &c, nil
}

// UpsertCustomer inserts or updates a namespace's Stripe customer mapping.
// created_at is stamped with the current time on insert; an existing row's
// created_at is left untouched (only stripe_customer_id updates on conflict).
func (s *Store) UpsertCustomer(ctx context.Context, c Customer) error {
	return s.q.UpsertBillingCustomer(ctx, db.UpsertBillingCustomerParams{
		Namespace:        c.Namespace,
		StripeCustomerID: c.StripeCustomerID,
		CreatedByULID:    c.CreatedByULID,
		CreatedAt:        formatTime(time.Now()),
	})
}

// SubscriptionByNamespace returns the namespace's current subscription, or
// nil, nil if it has none: the most recently updated LIVE row, falling back
// to the most recently updated ended (canceled, incomplete_expired) row only
// when no live row exists. Preferring live rows matters once a namespace has
// canceled and subscribed again: a late event for the old subscription bumps
// its updated_at, and must not make grace (PlanState) and the billing pages
// read the dead subscription over the live one.
func (s *Store) SubscriptionByNamespace(ctx context.Context, ns string) (*Subscription, error) {
	row, err := s.q.GetBillingSubscriptionByNamespace(ctx, ns)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sub := subscriptionFromRow(row)
	return &sub, nil
}

// Subscription returns the subscription by Stripe subscription id, or nil,
// nil if it does not exist.
func (s *Store) Subscription(ctx context.Context, id string) (*Subscription, error) {
	row, err := s.q.GetBillingSubscription(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sub := subscriptionFromRow(row)
	return &sub, nil
}

// ListSubscriptions returns every subscription, ordered by namespace.
func (s *Store) ListSubscriptions(ctx context.Context) ([]Subscription, error) {
	rows, err := s.q.ListBillingSubscriptions(ctx)
	if err != nil {
		return nil, err
	}
	subs := make([]Subscription, len(rows))
	for i, row := range rows {
		subs[i] = subscriptionFromRow(row)
	}
	return subs, nil
}

// SubscriptionsByNamespace returns every subscription row recorded for ns,
// whatever its status: account deletion must cancel all of them, not just
// the most recent one SubscriptionByNamespace reports.
func (s *Store) SubscriptionsByNamespace(ctx context.Context, ns string) ([]Subscription, error) {
	rows, err := s.q.ListBillingSubscriptionsByNamespace(ctx, ns)
	if err != nil {
		return nil, err
	}
	subs := make([]Subscription, len(rows))
	for i, row := range rows {
		subs[i] = subscriptionFromRow(row)
	}
	return subs, nil
}

// UpsertSubscription inserts or updates a subscription's Stripe-sourced
// fields (status, price, quantity, current period end). It never touches
// grace_until; use SetGrace/ClearGrace for that.
func (s *Store) UpsertSubscription(ctx context.Context, sub Subscription) error {
	return s.q.UpsertBillingSubscription(ctx, db.UpsertBillingSubscriptionParams{
		StripeSubscriptionID: sub.ID,
		Namespace:            sub.Namespace,
		Status:               sub.Status,
		PriceID:              sub.PriceID,
		Quantity:             int64(sub.Quantity),
		CurrentPeriodEnd:     formatTime(sub.CurrentPeriodEnd),
		UpdatedAt:            formatTime(time.Now()),
		StripeCustomerID:     sub.CustomerID,
	})
}

// UpdateSubscriptionQuantity bumps only quantity and updated_at on the
// subscription row, by design leaving status/price_id/current_period_end
// untouched -- unlike UpsertSubscription's full-row upsert, a concurrent
// webhook write to those fields (including one this very quantity update
// triggers) is never clobbered. Seat-sync's only local write path; see
// httpapi.Server.seatSyncSubscription.
func (s *Store) UpdateSubscriptionQuantity(ctx context.Context, subID string, quantity int, now time.Time) error {
	return s.q.UpdateBillingSubscriptionQuantity(ctx, db.UpdateBillingSubscriptionQuantityParams{
		Quantity:             int64(quantity),
		UpdatedAt:            formatTime(now),
		StripeSubscriptionID: subID,
	})
}

// SetGrace starts a grace window ending at until, but only if the
// subscription has no grace window running yet — a retried payment failure
// while already in grace is a no-op, so it never extends the window.
func (s *Store) SetGrace(ctx context.Context, subID string, until time.Time) error {
	return s.q.SetBillingSubscriptionGrace(ctx, db.SetBillingSubscriptionGraceParams{
		GraceUntil:           formatTime(until),
		UpdatedAt:            formatTime(time.Now()),
		StripeSubscriptionID: subID,
	})
}

// ClearGrace ends any grace window on a subscription (e.g. on invoice.paid).
func (s *Store) ClearGrace(ctx context.Context, subID string) error {
	return s.q.ClearBillingSubscriptionGrace(ctx, db.ClearBillingSubscriptionGraceParams{
		UpdatedAt:            formatTime(time.Now()),
		StripeSubscriptionID: subID,
	})
}

// GraceExpired returns live subscriptions whose grace window ended before
// now: candidates for the grace sweeper. The expired marker is kept on the
// row (see grantsPro), so a row keeps surfacing here until invoice.paid
// clears it or the subscription ends; the sweeper is idempotent over it.
func (s *Store) GraceExpired(ctx context.Context, now time.Time) ([]Subscription, error) {
	rows, err := s.q.ListBillingSubscriptionsGraceExpired(ctx, formatTime(now))
	if err != nil {
		return nil, err
	}
	subs := make([]Subscription, len(rows))
	for i, row := range rows {
		subs[i] = subscriptionFromRow(row)
	}
	return subs, nil
}

// InGrace returns live subscriptions whose grace window has not ended at
// now: the ones the grace notices warn about.
func (s *Store) InGrace(ctx context.Context, now time.Time) ([]Subscription, error) {
	rows, err := s.q.ListBillingSubscriptionsInGrace(ctx, formatTime(now))
	if err != nil {
		return nil, err
	}
	subs := make([]Subscription, len(rows))
	for i, row := range rows {
		subs[i] = subscriptionFromRow(row)
	}
	return subs, nil
}

// DeleteSubscription removes a subscription row (e.g. on
// customer.subscription.deleted).
func (s *Store) DeleteSubscription(ctx context.Context, subID string) error {
	return s.q.DeleteBillingSubscription(ctx, subID)
}

// InsertEvent records a webhook event by its Stripe event id, the
// idempotency key. It reports whether the event was newly inserted; false
// means this is a replay (the row already existed) and the caller should
// skip reprocessing.
func (s *Store) InsertEvent(ctx context.Context, id, typ string, payload []byte, receivedAt time.Time) (bool, error) {
	n, err := s.q.InsertBillingEvent(ctx, db.InsertBillingEventParams{
		StripeEventID: id,
		Type:          typ,
		Payload:       string(payload),
		ReceivedAt:    formatTime(receivedAt),
	})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// EventProcessed reports whether the recorded webhook event with this Stripe
// event id has already finished processing successfully. false covers both
// "never received" and "received but its last processing attempt failed (or
// crashed before marking a result)" -- the caller (the webhook handler)
// distinguishes a true replay (skip: already succeeded) from a retried
// delivery worth reprocessing using this, since a retried failure must not
// be silently swallowed by the InsertEvent idempotency check alone.
func (s *Store) EventProcessed(ctx context.Context, id string) (bool, error) {
	row, err := s.q.GetBillingEvent(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.ProcessedAt != "" && row.Error == "", nil
}

// MarkEventProcessed records when a webhook event finished processing, and
// any error encountered (empty string on success). Stripe allows concurrent
// or out-of-order duplicate deliveries of the same event, so a success
// outcome always overwrites (MarkBillingEventProcessed), but a failure
// outcome goes through the guarded MarkBillingEventFailedIfNotSucceeded
// instead: it is a no-op if the row already records a success, so a slower
// duplicate's failure can never clobber a faster duplicate's already-recorded
// success and flip EventProcessed back to false.
func (s *Store) MarkEventProcessed(ctx context.Context, id string, processedAt time.Time, procErr string) error {
	if procErr == "" {
		return s.q.MarkBillingEventProcessed(ctx, db.MarkBillingEventProcessedParams{
			ProcessedAt:   formatTime(processedAt),
			Error:         procErr,
			StripeEventID: id,
		})
	}
	return s.q.MarkBillingEventFailedIfNotSucceeded(ctx, db.MarkBillingEventFailedIfNotSucceededParams{
		ProcessedAt:   formatTime(processedAt),
		Error:         procErr,
		StripeEventID: id,
	})
}

// RecentEvents returns the most recently received webhook events, newest
// first, up to limit.
func (s *Store) RecentEvents(ctx context.Context, limit int) ([]db.BillingEvent, error) {
	return s.q.ListRecentBillingEvents(ctx, int64(limit))
}

// graceEndsOf is the payment-failure grace deadline of ns's owned
// subscriptions at now (PlanState's GraceEnds), zero when none applies.
//
// It looks at every pro-status subscription billed to the namespace's
// current customer (ownedOf), not at one row, because a namespace can hold
// several and the resolver turns an expired deadline into free:
//
//   - Any such subscription with no grace window (paid up) means the
//     namespace is not in grace at all: zero, and the stored tier governs.
//     A live sibling must not be overridden by another subscription's
//     expired window.
//   - Otherwise the latest running deadline, if any (in grace).
//   - Otherwise the latest expired deadline (the resolver's defensive free,
//     matching what the grace sweeper writes), or zero when there is none.
func graceEndsOf(subs []Subscription, now time.Time) time.Time {
	var running, expired time.Time
	for _, sub := range subs {
		if tierForStatus(sub.Status) != plans.TierPro {
			continue
		}
		switch g := sub.GraceUntil; {
		case g.IsZero():
			return time.Time{}
		case now.Before(g):
			if g.After(running) {
				running = g
			}
		default:
			if g.After(expired) {
				expired = g
			}
		}
	}
	if !running.IsZero() {
		return running
	}
	return expired
}

// PlanState implements StateSource: the namespace's owner, stored tier
// and grace deadline from one query (GetNamespacePlanState).
func (s *Store) PlanState(ctx context.Context, ns string) (PlanState, error) {
	rows, err := s.q.GetNamespacePlanState(ctx, ns)
	if err != nil {
		return PlanState{}, err
	}
	st := PlanState{Tier: plans.TierFree}
	var planTier plans.Tier
	var cust *Customer
	var subs []Subscription
	for _, r := range rows {
		switch r.Kind {
		case "user", "org":
			st.OwnerFound = true
		case "plan":
			planTier = plans.Tier(r.A)
		case "customer":
			cust = &Customer{Namespace: ns, StripeCustomerID: r.A}
		case "sub":
			subs = append(subs, Subscription{Namespace: ns, Status: r.A, CustomerID: r.B,
				GraceUntil: parseTime("grace_until", ns, r.C)})
		}
	}
	if st.OwnerFound && planTier != "" {
		st.Tier = planTier
	}
	st.GraceEnds = graceEndsOf(ownedOf(cust, subs), time.Now())
	return st, nil
}

// NamespaceTier is the tier ns's subscriptions grant together at now: pro
// when any subscription billed to ns's CURRENT customer (ownedSubscriptions)
// grants pro (grantsPro), free otherwise. Every Stripe-driven plan write
// derives the tier here, never from the one subscription an event or a
// reconcile fix is about: after a cancel and re-subscribe, or with a second
// subscription created in the Stripe dashboard, one subscription ending (or
// running out of grace) must not write free over a live sibling.
func (s *Store) NamespaceTier(ctx context.Context, ns string, now time.Time) (plans.Tier, error) {
	subs, err := s.ownedSubscriptions(ctx, ns)
	if err != nil {
		return plans.TierFree, err
	}
	for _, sub := range subs {
		if grantsPro(sub, now) {
			return plans.TierPro, nil
		}
	}
	return plans.TierFree, nil
}

// ownedSubscriptions returns ns's subscription rows billed to its current
// customer: the same ownership rule as the webhook's customerOwns, applied
// per row, so a subscription billed to another customer never raises (or
// holds up) the tier. Rows with no recorded customer (written before
// migration 00024) count as the current customer's, which is what every row
// meant before ownership was recorded; the reconcile fills them in.
func (s *Store) ownedSubscriptions(ctx context.Context, ns string) ([]Subscription, error) {
	cust, err := s.CustomerByNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("load customer for %s: %w", ns, err)
	}
	subs, err := s.SubscriptionsByNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("list subscriptions for %s: %w", ns, err)
	}
	return ownedOf(cust, subs), nil
}

// ownedOf is subs less the ones billed to a customer other than cust.
func ownedOf(cust *Customer, subs []Subscription) []Subscription {
	owned := subs[:0]
	for _, sub := range subs {
		if sub.CustomerID != "" && (cust == nil || sub.CustomerID != cust.StripeCustomerID) {
			continue
		}
		owned = append(owned, sub)
	}
	return owned
}

// grantsPro reports whether one subscription grants pro at now: its status
// is pro-granting (tierForStatus: active, trialing, past_due, unpaid) and
// its payment-failure grace window has not run out. "Past due past grace"
// is exactly what the resolver already reads as free and what the grace
// sweeper demotes, so an expired window takes the subscription out of the
// pro-granting set. The expired marker stays on the row until invoice.paid
// clears it (the sweeper leaves it), so a later recompute (say a
// past_due -> unpaid update) cannot bring the tier back without a payment.
func grantsPro(sub Subscription, now time.Time) bool {
	if tierForStatus(sub.Status) != plans.TierPro {
		return false
	}
	return sub.GraceUntil.IsZero() || now.Before(sub.GraceUntil)
}

// SwapCheckoutSession records sessionID as ns's open Checkout Session and
// returns the one it replaced ("" when none was recorded). Read and write
// are one transaction, so two concurrent checkouts for the same namespace
// each see a distinct predecessor and together expire every session but the
// last: the caller (httpapi's StartCheckout) expires whatever this returns.
func (s *Store) SwapCheckoutSession(ctx context.Context, ns, sessionID string) (string, error) {
	var prev string
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		// A retried transaction runs this again, and a retry that finds no
		// row must not return the first attempt's predecessor.
		prev = ""
		got, err := q.GetBillingCheckoutSession(ctx, ns)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			prev = got
		}
		return q.UpsertBillingCheckoutSession(ctx, db.UpsertBillingCheckoutSessionParams{
			Namespace:       ns,
			StripeSessionID: sessionID,
			CreatedAt:       formatTime(time.Now()),
		})
	})
	if err != nil {
		return "", err
	}
	return prev, nil
}

// CheckoutSession returns ns's recorded open Checkout Session id, or "" when
// none is recorded.
func (s *Store) CheckoutSession(ctx context.Context, ns string) (string, error) {
	id, err := s.q.GetBillingCheckoutSession(ctx, ns)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// RestoreCheckoutSession undoes a SwapCheckoutSession whose new session was
// abandoned: it puts prev back, but only while the row still names
// sessionID, so it never clobbers a newer concurrent checkout. An empty prev
// clears the row instead.
func (s *Store) RestoreCheckoutSession(ctx context.Context, ns, sessionID, prev string) error {
	if prev == "" {
		return s.ClearCheckoutSession(ctx, ns, sessionID)
	}
	return s.q.ReplaceBillingCheckoutSessionIfMatch(ctx, db.ReplaceBillingCheckoutSessionIfMatchParams{
		NewSessionID: prev,
		Namespace:    ns,
		OldSessionID: sessionID,
	})
}

// ClearCheckoutSession forgets ns's open Checkout Session when it is
// sessionID (the one that just completed, or was abandoned). A no-op when a
// newer session has since replaced it.
func (s *Store) ClearCheckoutSession(ctx context.Context, ns, sessionID string) error {
	return s.q.DeleteBillingCheckoutSessionIfMatch(ctx, db.DeleteBillingCheckoutSessionIfMatchParams{
		Namespace:       ns,
		StripeSessionID: sessionID,
	})
}

// ForgetNamespace removes every local billing record keyed by ns: its
// customer mapping, all of its subscription rows, and its recorded open
// checkout session, in one transaction. Called when the account owning ns is
// deleted. These tables are keyed by the namespace STRING and freed handles
// can be claimed again, so without this the next owner of the handle would
// inherit the old Stripe customer (and through the portal, its invoices,
// email and saved cards) and have the old subscription's webhooks applied to
// their plan. The Stripe-side customer is left alone, for the records.
func (s *Store) ForgetNamespace(ctx context.Context, ns string) error {
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if err := q.DeleteBillingCustomer(ctx, ns); err != nil {
			return fmt.Errorf("delete customer: %w", err)
		}
		if err := q.DeleteBillingSubscriptionsByNamespace(ctx, ns); err != nil {
			return fmt.Errorf("delete subscriptions: %w", err)
		}
		if err := q.DeleteBillingCheckoutSession(ctx, ns); err != nil {
			return fmt.Errorf("delete checkout session: %w", err)
		}
		return nil
	})
}
