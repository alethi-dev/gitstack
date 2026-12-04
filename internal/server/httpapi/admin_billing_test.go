package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v82"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// billingAdminServer wires a Server with plans + billing store + a fake
// (never-called-over-the-network) billing client + applier over a fresh DB
// seeded with user "alice" and org "acme". Mirrors stripeWebhookServer's
// pattern (stripe_webhook_test.go) so admin billing handler tests never make
// a live Stripe call.
func billingAdminServer(t *testing.T) (*Server, *plans.Store, *billing.Store) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	ctx := context.Background()
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}

	planStore := plans.New(sqlDB)
	billingStore := billing.NewStore(sqlDB)
	billingClient := billing.NewClient(config.StripeConfig{SecretKey: "sk_test_fake"})
	applier := billing.NewApplier(billingStore, planStore, nil, nil)

	// Plan enforcement stays off: NamespaceWritable's ReadOnly path needs a
	// repos store (billing.UsageSource) this test server doesn't wire, and
	// that combination is already covered by plan_gate_test.go. With
	// enforcement off, NamespaceWritable fails open (never read-only),
	// which is what every assertion below expects.
	s := &Server{cfg: &config.Config{}, sqlDB: sqlDB}
	s.plans = planStore
	s.WithBilling(billingClient)
	s.WithBillingStore(billingStore)
	s.WithBillingApplier(applier)
	s.WithBillingResolver(billing.NewResolver(billingStore, true))
	return s, planStore, billingStore
}

func getBilling(t *testing.T, s *Server, ns string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/admin/namespaces/"+ns+"/billing", nil)
	r = withURLParam(r, "ns", ns)
	w := httptest.NewRecorder()
	s.handleAdminGetBilling(w, r)
	return w
}

func decodeBillingResponse(t *testing.T, w *httptest.ResponseRecorder) adminBillingResponse {
	t.Helper()
	var resp adminBillingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	return resp
}

func TestHandleAdminGetBillingUnknownNamespace(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	w := getBilling(t, s, "ghost")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s; want 404", w.Code, w.Body.String())
	}
}

func TestHandleAdminGetBillingFreeNamespaceNoCustomer(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	w := getBilling(t, s, "alice")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	resp := decodeBillingResponse(t, w)
	if resp.Tier != "free" || resp.ManagedBy != plans.ManagedManual || resp.OwnerKind != "user" {
		t.Errorf("resp = %+v; want free/manual/user", resp)
	}
	if resp.CustomerID != "" || resp.DashboardURL != "" {
		t.Errorf("resp = %+v; want no customer/dashboard link for an unprovisioned namespace", resp)
	}
	if resp.SeatsCurrent != 1 {
		t.Errorf("SeatsCurrent = %d; want 1 for a personal namespace", resp.SeatsCurrent)
	}
	if resp.Effective.Tier != "free" || resp.Effective.ReadOnly {
		t.Errorf("Effective = %+v; want free/not-read-only", resp.Effective)
	}
}

func TestHandleAdminGetBillingWithCustomerAndSubscription(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx := context.Background()
	if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	if err := billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_1"}); err != nil {
		t.Fatalf("UpsertCustomer: %v", err)
	}
	periodEnd := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_1", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly",
		Quantity: 4, CurrentPeriodEnd: periodEnd,
	}); err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}

	w := getBilling(t, s, "acme")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	resp := decodeBillingResponse(t, w)
	if resp.Namespace != "acme" || resp.OwnerKind != "org" || resp.Tier != "pro" || resp.ManagedBy != "stripe" {
		t.Errorf("resp = %+v; want acme/org/pro/stripe", resp)
	}
	// billingAdminServer wires a sk_test_fake key, so the dashboard link must
	// carry the /test/ path segment (see TestHandleAdminGetBillingDashboardURLLiveMode
	// for the sk_live_ case).
	if resp.CustomerID != "cus_1" || resp.DashboardURL != "https://dashboard.stripe.com/test/customers/cus_1" {
		t.Errorf("resp = %+v; want customer_id=cus_1 and a test-mode dashboard link", resp)
	}
	if resp.Subscription.ID != "sub_1" || resp.Subscription.Status != "active" || resp.Subscription.Quantity != 4 {
		t.Errorf("Subscription = %+v; want sub_1/active/4", resp.Subscription)
	}
	if !strings.HasPrefix(resp.Subscription.CurrentPeriodEnd, "2026-08-17") {
		t.Errorf("CurrentPeriodEnd = %q; want 2026-08-17 prefix", resp.Subscription.CurrentPeriodEnd)
	}
	if resp.Effective.Tier != "pro" || resp.Effective.ReadOnly {
		t.Errorf("Effective = %+v; want pro/not-read-only", resp.Effective)
	}
}

// TestHandleAdminGetBillingDashboardURLLiveMode pins the sk_live_ half of
// the dashboard-link mode fixed alongside the sk_test_ case exercised by
// TestHandleAdminGetBillingWithCustomerAndSubscription (whose fixture uses a
// sk_test_ key): a namespace whose billing client is configured with a
// sk_live_ key must get a live-mode dashboard link, with no /test/ segment.
func TestHandleAdminGetBillingDashboardURLLiveMode(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	s.WithBilling(billing.NewClient(config.StripeConfig{SecretKey: "sk_live_fake"}))
	ctx := context.Background()
	if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	if err := billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_2"}); err != nil {
		t.Fatalf("UpsertCustomer: %v", err)
	}

	w := getBilling(t, s, "acme")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	resp := decodeBillingResponse(t, w)
	if resp.DashboardURL != "https://dashboard.stripe.com/customers/cus_2" {
		t.Errorf("DashboardURL = %q; want a live-mode link with no /test/ segment", resp.DashboardURL)
	}
}

func TestHandleAdminBillingEventsListsRecentDeliveriesWithoutPayloadByDefault(t *testing.T) {
	t.Parallel()
	s, _, billingStore := billingAdminServer(t)
	ctx := context.Background()
	if _, err := billingStore.InsertEvent(ctx, "evt_1", "checkout.session.completed", []byte(`{"customer_email":"a@b.com"}`), time.Now()); err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}
	if err := billingStore.MarkEventProcessed(ctx, "evt_1", time.Now(), "boom: processing failed"); err != nil {
		t.Fatalf("MarkEventProcessed: %v", err)
	}

	r := httptest.NewRequest("GET", "/api/v1/admin/billing/events", nil)
	w := httptest.NewRecorder()
	s.handleAdminBillingEvents(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var out struct {
		Events []adminBillingEvent `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Events) != 1 {
		t.Fatalf("events = %+v; want 1", out.Events)
	}
	ev := out.Events[0]
	if ev.ID != "evt_1" || ev.Type != "checkout.session.completed" || ev.Error != "boom: processing failed" {
		t.Errorf("event = %+v; want evt_1/checkout.session.completed/boom error", ev)
	}
	if ev.Payload != nil {
		t.Errorf("Payload = %s; want omitted by default (no ?payload=1)", ev.Payload)
	}
}

func TestHandleAdminBillingEventsIncludesPayloadWhenRequested(t *testing.T) {
	t.Parallel()
	s, _, billingStore := billingAdminServer(t)
	ctx := context.Background()
	if _, err := billingStore.InsertEvent(ctx, "evt_2", "invoice.paid", []byte(`{"id":"in_1"}`), time.Now()); err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}

	r := httptest.NewRequest("GET", "/api/v1/admin/billing/events?payload=1", nil)
	w := httptest.NewRecorder()
	s.handleAdminBillingEvents(w, r)
	var out struct {
		Events []adminBillingEvent `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Events) != 1 || string(out.Events[0].Payload) != `{"id":"in_1"}` {
		t.Fatalf("events = %+v; want payload included", out.Events)
	}
}

func TestHandleAdminBillingEventsLimitValidation(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	for _, raw := range []string{"0", "-1", "abc"} {
		r := httptest.NewRequest("GET", "/api/v1/admin/billing/events?limit="+raw, nil)
		w := httptest.NewRecorder()
		s.handleAdminBillingEvents(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("limit=%q status = %d; want 400", raw, w.Code)
		}
	}
	// Over the cap is clamped, not rejected.
	r := httptest.NewRequest("GET", "/api/v1/admin/billing/events?limit=99999", nil)
	w := httptest.NewRecorder()
	s.handleAdminBillingEvents(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("limit over cap status = %d; want 200 (clamped)", w.Code)
	}
}

func postReconcile(t *testing.T, s *Server, fix bool) *httptest.ResponseRecorder {
	t.Helper()
	body := "{}"
	if fix {
		body = `{"fix":true}`
	}
	r := httptest.NewRequest("POST", "/api/v1/admin/billing/reconcile", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleAdminBillingReconcile(w, r)
	return w
}

func TestHandleAdminBillingReconcileBadBodyRejected(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	r := httptest.NewRequest("POST", "/api/v1/admin/billing/reconcile", strings.NewReader(`{not json`))
	w := httptest.NewRecorder()
	s.handleAdminBillingReconcile(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s; want 400", w.Code, w.Body.String())
	}
}

func TestHandleAdminBillingReconcileEmptyBodyDefaultsFixFalse(t *testing.T) {
	t.Parallel()
	s, _, _ := billingAdminServer(t)
	r := httptest.NewRequest("POST", "/api/v1/admin/billing/reconcile", nil)
	w := httptest.NewRecorder()
	s.handleAdminBillingReconcile(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp adminBillingReconcileResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Checked != 0 || resp.Fixed != 0 {
		t.Errorf("resp = %+v; want checked=0 fixed=0 with no local subscriptions", resp)
	}
}

// TestHandleAdminBillingReconcileFixCorrectsDriftAndAudits exercises the
// handler end to end with the Stripe fetch stubbed via
// s.billingSubscriptionFetch (never a live call): seeds a local subscription
// that disagrees with the stubbed "live" view, then asserts the drift is
// fixed, the plan is reasserted, and an admin_audit row is recorded.
func TestHandleAdminBillingReconcileFixCorrectsDriftAndAudits(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx := context.Background()
	if err := planStore.SetManaged(ctx, "acme", plans.TierFree, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_1", Namespace: "acme", Status: "canceled", PriceID: "price_pro_monthly", Quantity: 1,
	}); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}
	if err := billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_acme"}); err != nil {
		t.Fatalf("seed customer: %v", err)
	}
	s.billingSubscriptionFetch = func(ctx context.Context, id string) (*stripe.Subscription, error) {
		return &stripe.Subscription{
			ID: "sub_1", Status: stripe.SubscriptionStatusActive, Customer: &stripe.Customer{ID: "cus_acme"},
			Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{
				Quantity: 3, Price: &stripe.Price{ID: "price_pro_monthly"},
			}}},
		}, nil
	}

	w := postReconcile(t, s, true)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp adminBillingReconcileResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Checked != 1 || resp.Fixed != 1 || len(resp.Drift) == 0 {
		t.Fatalf("resp = %+v; want checked=1 fixed=1 with drift reported", resp)
	}
	if tier, _ := planStore.Tier(ctx, "acme"); tier != plans.TierPro {
		t.Errorf("plan tier after fix = %q; want pro", tier)
	}
	audit, err := db.New(s.sqlDB).ListAdminAudit(ctx, db.ListAdminAuditParams{Lim: 10, Off: 0})
	if err != nil {
		t.Fatalf("ListAdminAudit: %v", err)
	}
	found := false
	for _, a := range audit {
		if a.Action == "billing.reconcile" {
			found = true
		}
	}
	if !found {
		t.Errorf("audit rows = %+v; want a billing.reconcile entry", audit)
	}
}

// The periodic job starts with a leading pass that fixes drift the same way
// the admin reconcile does (plan re-asserted through the webhook's writePlan)
// and leaves terminal rows to rest without a Stripe read.
func TestStartBillingReconcileFixesDrift(t *testing.T) {
	t.Parallel()
	s, planStore, billingStore := billingAdminServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	for _, sub := range []billing.Subscription{
		{ID: "sub_live", Namespace: "acme", Status: "active", PriceID: "price_pro_monthly", Quantity: 1},
		{ID: "sub_dead", Namespace: "alice", Status: "canceled", PriceID: "price_pro_monthly", Quantity: 1},
	} {
		if err := billingStore.UpsertSubscription(ctx, sub); err != nil {
			t.Fatalf("seed %s: %v", sub.ID, err)
		}
	}
	if err := billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_acme"}); err != nil {
		t.Fatalf("seed customer: %v", err)
	}
	fetched := make(chan string, 4)
	s.billingSubscriptionFetch = func(_ context.Context, id string) (*stripe.Subscription, error) {
		fetched <- id
		// A dropped customer.subscription.deleted: Stripe says it ended.
		return &stripe.Subscription{ID: id, Status: stripe.SubscriptionStatusCanceled, Customer: &stripe.Customer{ID: "cus_acme"},
			Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{
				Quantity: 1, Price: &stripe.Price{ID: "price_pro_monthly"},
			}}},
		}, nil
	}

	s.WithJobs(jobs.NewLocal())
	s.StartBillingReconcile(ctx)
	select {
	case id := <-fetched:
		if id != "sub_live" {
			t.Fatalf("fetched %q; want only sub_live (terminal rows are skipped)", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leading reconcile pass never ran")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if tier, _ := planStore.Tier(ctx, "acme"); tier == plans.TierFree {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("plan never dropped to free after the reconcile saw the subscription canceled")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Billing disabled means no loop at all: a server without Stripe or billing
// stores returns at once instead of starting a job that would dereference
// them.
func TestStartBillingReconcileNoOpWithoutBilling(t *testing.T) {
	t.Parallel()
	s := &Server{cfg: &config.Config{}}
	s.StartBillingReconcile(context.Background()) // must not panic on unwired stores
}
