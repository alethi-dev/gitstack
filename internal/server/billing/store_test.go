package billing_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestCustomerRoundTrip(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	store := billing.NewStore(sqlDB)
	dbq := db.New(sqlDB)

	if got, err := store.CustomerByNamespace(ctx, "acme"); err != nil || got != nil {
		t.Fatalf("CustomerByNamespace(unknown) = %+v, %v; want nil, nil", got, err)
	}
	if got, err := store.CustomerByStripeID(ctx, "cus_123"); err != nil || got != nil {
		t.Fatalf("CustomerByStripeID(unknown) = %+v, %v; want nil, nil", got, err)
	}

	want := billing.Customer{Namespace: "acme", StripeCustomerID: "cus_123", CreatedByULID: "01J000000000000000000000A0"}
	if err := store.UpsertCustomer(ctx, want); err != nil {
		t.Fatalf("UpsertCustomer: %v", err)
	}

	got, err := store.CustomerByNamespace(ctx, "acme")
	if err != nil || got == nil {
		t.Fatalf("CustomerByNamespace: %+v, %v", got, err)
	}
	if *got != want {
		t.Errorf("CustomerByNamespace = %+v; want %+v", *got, want)
	}

	got, err = store.CustomerByStripeID(ctx, "cus_123")
	if err != nil || got == nil {
		t.Fatalf("CustomerByStripeID: %+v, %v", got, err)
	}
	if *got != want {
		t.Errorf("CustomerByStripeID = %+v; want %+v", *got, want)
	}

	row, err := dbq.GetBillingCustomer(ctx, "acme")
	if err != nil || row.CreatedAt == "" {
		t.Fatalf("GetBillingCustomer (after insert): %+v, %v; want non-empty created_at", row, err)
	}
	createdAt := row.CreatedAt

	// Upsert with a new Stripe customer id AND a different created_by_ulid
	// updates in place (namespace is the conflict key) but must not clobber
	// created_by_ulid or created_at -- both are insert-only per
	// UpsertCustomer's doc comment.
	updated := billing.Customer{Namespace: "acme", StripeCustomerID: "cus_456", CreatedByULID: "01J000000000000000000000B0"}
	if err := store.UpsertCustomer(ctx, updated); err != nil {
		t.Fatalf("UpsertCustomer (update): %v", err)
	}
	got, err = store.CustomerByNamespace(ctx, "acme")
	if err != nil || got == nil || got.StripeCustomerID != "cus_456" {
		t.Fatalf("CustomerByNamespace after update = %+v, %v; want cus_456", got, err)
	}
	if got.CreatedByULID != want.CreatedByULID {
		t.Errorf("CreatedByULID after conflict = %q; want unchanged %q", got.CreatedByULID, want.CreatedByULID)
	}
	row, err = dbq.GetBillingCustomer(ctx, "acme")
	if err != nil || row.CreatedAt != createdAt {
		t.Errorf("created_at after conflict = %q, %v; want unchanged %q", row.CreatedAt, err, createdAt)
	}
}

func TestSubscriptionRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))

	if got, err := store.Subscription(ctx, "sub_123"); err != nil || got != nil {
		t.Fatalf("Subscription(unknown) = %+v, %v; want nil, nil", got, err)
	}
	if got, err := store.SubscriptionByNamespace(ctx, "acme"); err != nil || got != nil {
		t.Fatalf("SubscriptionByNamespace(unknown) = %+v, %v; want nil, nil", got, err)
	}

	periodEnd := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
	sub := billing.Subscription{
		ID:               "sub_123",
		Namespace:        "acme",
		Status:           "active",
		PriceID:          "price_pro_monthly",
		Quantity:         3,
		CurrentPeriodEnd: periodEnd,
	}
	if err := store.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}

	got, err := store.Subscription(ctx, "sub_123")
	if err != nil || got == nil {
		t.Fatalf("Subscription: %+v, %v", got, err)
	}
	if got.Namespace != "acme" || got.Status != "active" || got.PriceID != "price_pro_monthly" || got.Quantity != 3 {
		t.Errorf("Subscription = %+v; want namespace/status/price/quantity to match", *got)
	}
	if !got.CurrentPeriodEnd.Equal(periodEnd) {
		t.Errorf("CurrentPeriodEnd = %v; want %v", got.CurrentPeriodEnd, periodEnd)
	}
	if !got.GraceUntil.IsZero() {
		t.Errorf("GraceUntil = %v; want zero (no grace window)", got.GraceUntil)
	}

	got, err = store.SubscriptionByNamespace(ctx, "acme")
	if err != nil || got == nil || got.ID != "sub_123" {
		t.Fatalf("SubscriptionByNamespace = %+v, %v", got, err)
	}

	// Update quantity via a second upsert (conflict on the subscription id).
	sub.Quantity = 5
	sub.Status = "past_due"
	if err := store.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("UpsertSubscription (update): %v", err)
	}
	got, err = store.Subscription(ctx, "sub_123")
	if err != nil || got == nil || got.Quantity != 5 || got.Status != "past_due" {
		t.Fatalf("Subscription after update = %+v, %v; want quantity=5 status=past_due", got, err)
	}

	list, err := store.ListSubscriptions(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "sub_123" {
		t.Fatalf("ListSubscriptions = %+v, %v", list, err)
	}

	if err := store.DeleteSubscription(ctx, "sub_123"); err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}
	if got, err := store.Subscription(ctx, "sub_123"); err != nil || got != nil {
		t.Fatalf("Subscription after delete = %+v, %v; want nil, nil", got, err)
	}
}

// SetGrace is set-once: a second call while a grace window is already
// running must not extend it. This is the core anti-abuse property from the
// design doc (retried payment failures never push the grace window out).
func TestSubscriptionGraceSetOnce(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))

	sub := billing.Subscription{ID: "sub_grace", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1}
	if err := store.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}

	first := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if err := store.SetGrace(ctx, "sub_grace", first); err != nil {
		t.Fatalf("SetGrace: %v", err)
	}
	got, err := store.Subscription(ctx, "sub_grace")
	if err != nil || got == nil || !got.GraceUntil.Equal(first) {
		t.Fatalf("GraceUntil after first SetGrace = %+v, %v; want %v", got, err, first)
	}

	// A second SetGrace while grace is already running is a no-op.
	second := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	if err := store.SetGrace(ctx, "sub_grace", second); err != nil {
		t.Fatalf("SetGrace (second): %v", err)
	}
	got, err = store.Subscription(ctx, "sub_grace")
	if err != nil || got == nil || !got.GraceUntil.Equal(first) {
		t.Fatalf("GraceUntil after second SetGrace = %+v, %v; want unchanged %v", got, err, first)
	}

	if err := store.ClearGrace(ctx, "sub_grace"); err != nil {
		t.Fatalf("ClearGrace: %v", err)
	}
	got, err = store.Subscription(ctx, "sub_grace")
	if err != nil || got == nil || !got.GraceUntil.IsZero() {
		t.Fatalf("GraceUntil after ClearGrace = %+v, %v; want zero", got, err)
	}

	// Grace can be set again once cleared.
	if err := store.SetGrace(ctx, "sub_grace", second); err != nil {
		t.Fatalf("SetGrace after clear: %v", err)
	}
	got, err = store.Subscription(ctx, "sub_grace")
	if err != nil || got == nil || !got.GraceUntil.Equal(second) {
		t.Fatalf("GraceUntil after re-SetGrace = %+v, %v; want %v", got, err, second)
	}
}

// UpsertSubscription's ON CONFLICT clause must never touch grace_until --
// wave 2/3 webhook processing (e.g. customer.subscription.updated landing
// mid-grace-window) depends on this. A future edit to the SET clause that
// adds grace_until would regress this silently without this test.
func TestUpsertSubscriptionPreservesGraceOnConflict(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))

	sub := billing.Subscription{ID: "sub_grace2", Namespace: "acme", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1}
	if err := store.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}
	until := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if err := store.SetGrace(ctx, "sub_grace2", until); err != nil {
		t.Fatalf("SetGrace: %v", err)
	}

	// Conflict-path upsert with a different status/quantity must not touch
	// grace_until.
	sub.Status = "active"
	sub.Quantity = 7
	if err := store.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("UpsertSubscription (conflict): %v", err)
	}
	got, err := store.Subscription(ctx, "sub_grace2")
	if err != nil || got == nil {
		t.Fatalf("Subscription: %+v, %v", got, err)
	}
	if got.Status != "active" || got.Quantity != 7 {
		t.Fatalf("Subscription after conflict upsert = %+v; want status=active quantity=7", *got)
	}
	if !got.GraceUntil.Equal(until) {
		t.Errorf("GraceUntil after conflict upsert = %v; want unchanged %v", got.GraceUntil, until)
	}
}

func TestGraceExpired(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))

	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	expired := billing.Subscription{ID: "sub_expired", Namespace: "acme", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1}
	notYet := billing.Subscription{ID: "sub_notyet", Namespace: "beta", Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1}
	current := billing.Subscription{ID: "sub_current", Namespace: "gamma", Status: "active", PriceID: "price_pro_monthly", Quantity: 1}
	for _, s := range []billing.Subscription{expired, notYet, current} {
		if err := store.UpsertSubscription(ctx, s); err != nil {
			t.Fatalf("UpsertSubscription(%s): %v", s.ID, err)
		}
	}
	if err := store.SetGrace(ctx, "sub_expired", now.Add(-time.Hour)); err != nil {
		t.Fatalf("SetGrace(expired): %v", err)
	}
	if err := store.SetGrace(ctx, "sub_notyet", now.Add(time.Hour)); err != nil {
		t.Fatalf("SetGrace(notyet): %v", err)
	}
	// sub_current has no grace window at all.

	list, err := store.GraceExpired(ctx, now)
	if err != nil {
		t.Fatalf("GraceExpired: %v", err)
	}
	if len(list) != 1 || list[0].ID != "sub_expired" {
		t.Fatalf("GraceExpired = %+v; want just sub_expired", list)
	}
}

func TestEventReplay(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))

	received := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	inserted, err := store.InsertEvent(ctx, "evt_1", "checkout.session.completed", []byte(`{"id":"evt_1"}`), received)
	if err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}
	if !inserted {
		t.Fatalf("InsertEvent (first) inserted = false; want true")
	}

	// A replay of the same event id is idempotent: not newly inserted.
	inserted, err = store.InsertEvent(ctx, "evt_1", "checkout.session.completed", []byte(`{"id":"evt_1"}`), received)
	if err != nil {
		t.Fatalf("InsertEvent (replay): %v", err)
	}
	if inserted {
		t.Fatalf("InsertEvent (replay) inserted = true; want false")
	}

	processedAt := received.Add(time.Second)
	if err := store.MarkEventProcessed(ctx, "evt_1", processedAt, ""); err != nil {
		t.Fatalf("MarkEventProcessed: %v", err)
	}

	events, err := store.RecentEvents(ctx, 10)
	if err != nil {
		t.Fatalf("RecentEvents: %v", err)
	}
	if len(events) != 1 || events[0].StripeEventID != "evt_1" {
		t.Fatalf("RecentEvents = %+v; want 1 event evt_1", events)
	}
	if events[0].Error != "" {
		t.Errorf("Error = %q; want empty on success", events[0].Error)
	}
	if events[0].ProcessedAt == "" {
		t.Errorf("ProcessedAt = %q; want non-empty after MarkEventProcessed", events[0].ProcessedAt)
	}

	// A second, distinct event with a processing error.
	if _, err := store.InsertEvent(ctx, "evt_2", "invoice.payment_failed", []byte(`{}`), received.Add(time.Minute)); err != nil {
		t.Fatalf("InsertEvent(evt_2): %v", err)
	}
	if err := store.MarkEventProcessed(ctx, "evt_2", received.Add(time.Minute+time.Second), "boom"); err != nil {
		t.Fatalf("MarkEventProcessed(evt_2): %v", err)
	}

	events, err = store.RecentEvents(ctx, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("RecentEvents = %+v, %v; want 2 events", events, err)
	}
	// received_at DESC: evt_2 (later) comes first.
	if events[0].StripeEventID != "evt_2" || events[0].Error != "boom" {
		t.Errorf("events[0] = %+v; want evt_2 with error boom", events[0])
	}
	if events[1].StripeEventID != "evt_1" {
		t.Errorf("events[1] = %+v; want evt_1", events[1])
	}

	// limit is respected.
	events, err = store.RecentEvents(ctx, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("RecentEvents(limit=1) = %+v, %v", events, err)
	}
}

// TestEventProcessed exercises the three states the webhook handler needs to
// distinguish: unknown, successfully processed (true replay), and received
// but not (yet) successfully processed -- a retry worth reprocessing rather
// than a fake no-op 200 (#182).
func TestEventProcessed(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))
	received := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)

	if done, err := store.EventProcessed(ctx, "evt_unknown"); err != nil || done {
		t.Fatalf("EventProcessed(unknown) = %v, %v; want false, nil", done, err)
	}

	if _, err := store.InsertEvent(ctx, "evt_pending", "checkout.session.completed", []byte(`{}`), received); err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}
	if done, err := store.EventProcessed(ctx, "evt_pending"); err != nil || done {
		t.Fatalf("EventProcessed(received, not yet marked) = %v, %v; want false, nil", done, err)
	}

	if err := store.MarkEventProcessed(ctx, "evt_pending", received.Add(time.Second), "boom"); err != nil {
		t.Fatalf("MarkEventProcessed(error): %v", err)
	}
	if done, err := store.EventProcessed(ctx, "evt_pending"); err != nil || done {
		t.Fatalf("EventProcessed(failed attempt) = %v, %v; want false, nil (must be retried, not treated as done)", done, err)
	}

	// A later successful attempt (the retry) flips it to done.
	if err := store.MarkEventProcessed(ctx, "evt_pending", received.Add(2*time.Second), ""); err != nil {
		t.Fatalf("MarkEventProcessed(success): %v", err)
	}
	if done, err := store.EventProcessed(ctx, "evt_pending"); err != nil || !done {
		t.Fatalf("EventProcessed(succeeded) = %v, %v; want true, nil", done, err)
	}
}

// TestMarkEventProcessedFailureNeverClobbersSuccess pins the fix for a
// concurrency gap: Stripe allows concurrent/out-of-order duplicate
// deliveries of the same event, so a slower goroutine's failed Apply attempt
// could race a faster goroutine's successful one and overwrite the success
// with an error -- flipping EventProcessed back to false and causing a
// needless reprocessing loop on Stripe's own retry of that failure.
// MarkEventProcessed's failure path now goes through the guarded
// MarkBillingEventFailedIfNotSucceeded query, which is a no-op once a
// success is already recorded.
func TestMarkEventProcessedFailureNeverClobbersSuccess(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))
	received := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)

	if _, err := store.InsertEvent(ctx, "evt_race", "checkout.session.completed", []byte(`{}`), received); err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}

	// Faster goroutine: succeeds first.
	if err := store.MarkEventProcessed(ctx, "evt_race", received.Add(time.Second), ""); err != nil {
		t.Fatalf("MarkEventProcessed(success): %v", err)
	}
	// Slower goroutine: a concurrent duplicate delivery's failure lands
	// after the success. It must be suppressed, not clobber the success.
	if err := store.MarkEventProcessed(ctx, "evt_race", received.Add(2*time.Second), "boom"); err != nil {
		t.Fatalf("MarkEventProcessed(failure after success): %v", err)
	}
	if done, err := store.EventProcessed(ctx, "evt_race"); err != nil || !done {
		t.Fatalf("EventProcessed(after failure-after-success) = %v, %v; want true, nil (failure write must be suppressed)", done, err)
	}
	events, err := store.RecentEvents(ctx, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("RecentEvents: %+v, %v", events, err)
	}
	if events[0].Error != "" {
		t.Errorf("Error = %q; want empty (the suppressed failure must not overwrite the success)", events[0].Error)
	}

	// The guard must not over-block: a second failure with no success
	// recorded yet still updates the error message.
	if _, err := store.InsertEvent(ctx, "evt_race2", "checkout.session.completed", []byte(`{}`), received); err != nil {
		t.Fatalf("InsertEvent(evt_race2): %v", err)
	}
	if err := store.MarkEventProcessed(ctx, "evt_race2", received.Add(time.Second), "first failure"); err != nil {
		t.Fatalf("MarkEventProcessed(evt_race2 first failure): %v", err)
	}
	if err := store.MarkEventProcessed(ctx, "evt_race2", received.Add(2*time.Second), "second failure"); err != nil {
		t.Fatalf("MarkEventProcessed(evt_race2 second failure): %v", err)
	}
	events, err = store.RecentEvents(ctx, 10)
	if err != nil {
		t.Fatalf("RecentEvents: %v", err)
	}
	var race2 *db.BillingEvent
	for i := range events {
		if events[i].StripeEventID == "evt_race2" {
			race2 = &events[i]
		}
	}
	if race2 == nil {
		t.Fatalf("evt_race2 not found in RecentEvents: %+v", events)
	}
	if race2.Error != "second failure" {
		t.Errorf("evt_race2 Error = %q; want %q (failure-after-failure is not blocked by the guard)", race2.Error, "second failure")
	}
}

// SwapCheckoutSession hands back the session it replaces; Restore and Clear
// are compare-and-swap on the session the caller swapped in, so neither can
// clobber a newer concurrent checkout's session.
func TestCheckoutSessionSwapRestoreClear(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))

	for _, step := range []struct{ id, wantPrev string }{
		{"cs_1", ""},
		{"cs_2", "cs_1"},
		{"cs_3", "cs_2"},
	} {
		prev, err := store.SwapCheckoutSession(ctx, "acme", step.id)
		if err != nil || prev != step.wantPrev {
			t.Fatalf("SwapCheckoutSession(%s) = %q, %v; want %q", step.id, prev, err, step.wantPrev)
		}
	}
	want := func(label, id string) {
		t.Helper()
		if got, err := store.CheckoutSession(ctx, "acme"); err != nil || got != id {
			t.Fatalf("%s: CheckoutSession = %q, %v; want %q", label, got, err, id)
		}
	}

	// A stale restore/clear (naming a session that is no longer recorded)
	// is a no-op.
	if err := store.RestoreCheckoutSession(ctx, "acme", "cs_2", "cs_1"); err != nil {
		t.Fatal(err)
	}
	want("stale restore", "cs_3")
	if err := store.ClearCheckoutSession(ctx, "acme", "cs_1"); err != nil {
		t.Fatal(err)
	}
	want("stale clear", "cs_3")

	// Restoring the current session puts its predecessor back.
	if err := store.RestoreCheckoutSession(ctx, "acme", "cs_3", "cs_2"); err != nil {
		t.Fatal(err)
	}
	want("restore", "cs_2")

	// Restoring to "" clears; clearing the current one forgets it.
	if err := store.RestoreCheckoutSession(ctx, "acme", "cs_2", ""); err != nil {
		t.Fatal(err)
	}
	want("restore to empty", "")
	if _, err := store.SwapCheckoutSession(ctx, "acme", "cs_4"); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearCheckoutSession(ctx, "acme", "cs_4"); err != nil {
		t.Fatal(err)
	}
	want("clear", "")
}

// PlanState's GraceEnds looks across every pro-status subscription on the
// current customer: a paid-up sibling means no grace applies (the resolver must not
// turn another subscription's expired window into free), otherwise the
// latest running window, otherwise the latest expired one. Ended
// subscriptions never count.
func TestPlanStateGraceAcrossSubscriptions(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	running, expired := now.Add(48*time.Hour), now.Add(-time.Hour)
	type row struct {
		status string
		grace  time.Time
	}
	for _, tc := range []struct {
		name string
		rows []row
		want time.Time
	}{
		{"none", nil, time.Time{}},
		{"paid-up sibling beats an expired window", []row{{"past_due", expired}, {"active", time.Time{}}}, time.Time{}},
		{"running window", []row{{"past_due", running}}, running},
		{"running beats expired", []row{{"past_due", expired}, {"unpaid", running}}, running},
		{"only expired", []row{{"past_due", expired}}, expired},
		{"ended subscription ignored", []row{{"canceled", running}}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := billing.NewStore(dbtest.Open(t))
			for i, r := range tc.rows {
				id := "sub_" + string(rune('a'+i))
				if err := store.UpsertSubscription(ctx, billing.Subscription{ID: id, Namespace: "acme", Status: r.status, PriceID: "p", Quantity: 1}); err != nil {
					t.Fatal(err)
				}
				if !r.grace.IsZero() {
					if err := store.SetGrace(ctx, id, r.grace); err != nil {
						t.Fatal(err)
					}
				}
			}
			st, err := store.PlanState(ctx, "acme")
			if err != nil || !st.GraceEnds.Equal(tc.want) {
				t.Errorf("GraceEnds = %v, %v; want %v", st.GraceEnds, err, tc.want)
			}
		})
	}
}

// StartTrial records the first start and answers it for every later ask.
func TestStartTrialKeepsTheFirstStart(t *testing.T) {
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))
	first := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	got, err := store.StartTrial(ctx, "acme", first)
	if err != nil || !got.Equal(first) {
		t.Fatalf("first StartTrial = %v, %v; want %v", got, err, first)
	}
	got, err = store.StartTrial(ctx, "acme", first.Add(72*time.Hour))
	if err != nil || !got.Equal(first) {
		t.Fatalf("second StartTrial = %v, %v; want the first start %v", got, err, first)
	}
	if got, ok, err := store.TrialStart(ctx, "acme"); err != nil || !ok || !got.Equal(first) {
		t.Fatalf("TrialStart = %v, %v, %v; want %v", got, ok, err, first)
	}
	if _, ok, err := store.TrialStart(ctx, "other"); err != nil || ok {
		t.Fatalf("TrialStart(other) = %v, %v; want no clock", ok, err)
	}
}
