package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stripe/stripe-go/v82"
	"github.com/stripe/stripe-go/v82/webhook"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

const stripeTestWebhookSecret = "whsec_test_e2e"

// checkoutCompletedPayload builds a minimal, API-version-stamped
// checkout.session.completed event body. api_version must match the pinned
// stripe-go SDK's expected train or ConstructEvent rejects it outright.
func checkoutCompletedPayload(eventID, ns, customerID, subID string) []byte {
	return []byte(`{"id":"` + eventID + `","type":"checkout.session.completed","api_version":"2025-08-27.basil",` +
		`"data":{"object":{"id":"cs_1","client_reference_id":"` + ns + `","customer":"` + customerID + `","subscription":"` + subID + `"}}}`)
}

// signedStripeRequest builds a POST /hooks/stripe request with a valid
// Stripe-Signature header for body, using stripe-go's own signed-payload
// helper (GenerateTestSignedPayload) rather than hand-rolled HMAC.
func signedStripeRequest(t *testing.T, body []byte, secret string) *http.Request {
	t.Helper()
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: body, Secret: secret})
	r := httptest.NewRequest(http.MethodPost, "/hooks/stripe", bytes.NewReader(signed.Payload))
	r.Header.Set("Stripe-Signature", signed.Header)
	return r
}

// stripeWebhookServer wires a Server with a live billing client (fake
// Stripe keys, never used to make real API calls), a billing store, and an
// Applier over a fresh DB seeded with user (and plan namespace) "acme".
// fetchSub scripts the Applier's subscription fetcher.
func stripeWebhookServer(t *testing.T, fetchSub billing.SubscriptionFetcher) (*Server, *billing.Store, *plans.Store) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertUser(context.Background(), db.InsertUserParams{ULID: "01J000000000000000000000A0", Handle: "acme", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}

	billingStore := billing.NewStore(sqlDB)
	planStore := plans.New(sqlDB)
	billingClient := billing.NewClient(config.StripeConfig{SecretKey: "sk_test_fake", WebhookSecret: stripeTestWebhookSecret})
	applier := billing.NewApplier(billingStore, planStore, nil, fetchSub)

	s := &Server{cfg: &config.Config{}}
	s.WithBilling(billingClient)
	s.WithBillingStore(billingStore)
	s.WithBillingApplier(applier)
	return s, billingStore, planStore
}

func TestStripeWebhookBadSignatureRejectedAndNotPersisted(t *testing.T) {
	t.Parallel()
	s, store, _ := stripeWebhookServer(t, nil)
	body := checkoutCompletedPayload("evt_bad_sig", "acme", "cus_1", "sub_1")
	r := httptest.NewRequest(http.MethodPost, "/hooks/stripe", bytes.NewReader(body))
	r.Header.Set("Stripe-Signature", "t=1,v1=deadbeef") // well-formed but wrong
	w := httptest.NewRecorder()
	s.handleStripeWebhook(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d; want 401", w.Code)
	}
	done, err := store.EventProcessed(context.Background(), "evt_bad_sig")
	if err != nil {
		t.Fatalf("EventProcessed: %v", err)
	}
	if done {
		t.Error("bad-signature delivery was persisted as processed; want nothing recorded")
	}
	if events, err := store.RecentEvents(context.Background(), 10); err != nil || len(events) != 0 {
		t.Fatalf("RecentEvents = %+v, %v; want none persisted for a bad signature", events, err)
	}
}

func TestStripeWebhookValidEventThenReplayIsNoOp(t *testing.T) {
	t.Parallel()
	fetchCalls := 0
	fetchSub := func(ctx context.Context, id string) (*stripe.Subscription, error) {
		fetchCalls++
		return &stripe.Subscription{
			ID: id, Status: stripe.SubscriptionStatusActive,
			Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{Quantity: 1, Price: &stripe.Price{ID: "price_pro_monthly"}}}},
		}, nil
	}
	s, _, planStore := stripeWebhookServer(t, fetchSub)
	body := checkoutCompletedPayload("evt_e2e_1", "acme", "cus_1", "sub_1")

	// First delivery: applies and flips the plan.
	w1 := httptest.NewRecorder()
	s.handleStripeWebhook(w1, signedStripeRequest(t, body, stripeTestWebhookSecret))
	if w1.Code != http.StatusOK {
		t.Fatalf("first delivery status = %d; want 200, body=%s", w1.Code, w1.Body.String())
	}
	tier, err := planStore.Tier(context.Background(), "acme")
	if err != nil || tier != plans.TierPro {
		t.Fatalf("Tier(acme) = %q, %v; want pro", tier, err)
	}
	if fetchCalls != 1 {
		t.Fatalf("fetchCalls after first delivery = %d; want 1", fetchCalls)
	}

	// Replay: same event id and body/signature. Must be a 200 no-op -- the
	// Applier (and its subscription fetch) must not run again.
	w2 := httptest.NewRecorder()
	s.handleStripeWebhook(w2, signedStripeRequest(t, body, stripeTestWebhookSecret))
	if w2.Code != http.StatusOK {
		t.Fatalf("replay status = %d; want 200", w2.Code)
	}
	if fetchCalls != 1 {
		t.Errorf("fetchCalls after replay = %d; want still 1 (no reprocessing)", fetchCalls)
	}
}

// TestStripeWebhookFailedProcessingIsRetried proves the fix for the gap
// where InsertEvent's insert/no-insert signal alone can't tell a genuine
// replay apart from Stripe retrying a delivery whose first attempt failed:
// a first attempt that errors must return 500 AND actually be reprocessed
// (not silently swallowed as a "replay") when Stripe redelivers.
func TestStripeWebhookFailedProcessingIsRetried(t *testing.T) {
	t.Parallel()
	attempt := 0
	fetchSub := func(ctx context.Context, id string) (*stripe.Subscription, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New("stripe api hiccup")
		}
		return &stripe.Subscription{
			ID: id, Status: stripe.SubscriptionStatusActive,
			Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{Quantity: 1, Price: &stripe.Price{ID: "price_pro_monthly"}}}},
		}, nil
	}
	s, store, planStore := stripeWebhookServer(t, fetchSub)
	body := checkoutCompletedPayload("evt_retry_1", "acme", "cus_1", "sub_1")

	// First delivery: the fetch fails, so the handler must 500.
	w1 := httptest.NewRecorder()
	s.handleStripeWebhook(w1, signedStripeRequest(t, body, stripeTestWebhookSecret))
	if w1.Code != http.StatusInternalServerError {
		t.Fatalf("first delivery status = %d; want 500", w1.Code)
	}
	if done, err := store.EventProcessed(context.Background(), "evt_retry_1"); err != nil || done {
		t.Fatalf("EventProcessed after failure = %v, %v; want false (not a successful outcome)", done, err)
	}
	if tier, _ := planStore.Tier(context.Background(), "acme"); tier != plans.TierFree {
		t.Fatalf("Tier(acme) after failed attempt = %q; want free (no partial write)", tier)
	}

	// Stripe redelivers the identical event: must be reprocessed, not
	// short-circuited as a replay, and this attempt succeeds.
	w2 := httptest.NewRecorder()
	s.handleStripeWebhook(w2, signedStripeRequest(t, body, stripeTestWebhookSecret))
	if w2.Code != http.StatusOK {
		t.Fatalf("retried delivery status = %d; want 200, body=%s", w2.Code, w2.Body.String())
	}
	if attempt != 2 {
		t.Fatalf("fetch attempts = %d; want 2 (retry actually reprocessed)", attempt)
	}
	tier, err := planStore.Tier(context.Background(), "acme")
	if err != nil || tier != plans.TierPro {
		t.Fatalf("Tier(acme) after retried success = %q, %v; want pro", tier, err)
	}
	if done, err := store.EventProcessed(context.Background(), "evt_retry_1"); err != nil || !done {
		t.Fatalf("EventProcessed after retried success = %v, %v; want true", done, err)
	}
}
