package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const (
	seatSyncOwnerULID  = "01J0000000000000000000000S" // 26-char Crockford ULID, ulid.Valid requires it
	seatSyncOrgHandle  = "seatorg"
	seatSyncUserHandle = "seatuser"
)

// seatSyncCall records one UpdateSubscriptionQuantity invocation.
type seatSyncCall struct {
	id  string
	qty int64
}

// fakeSeatUpdater is the seatUpdater test double: it records every call and
// returns a canned error (nil by default), so tests can assert both "did we
// call Stripe" and "what happened when Stripe failed" without any network
// dependency -- satisfying the acceptance criteria's "stubbed Stripe call".
type fakeSeatUpdater struct {
	calls []seatSyncCall
	err   error
}

func (f *fakeSeatUpdater) UpdateSubscriptionQuantity(_ context.Context, subscriptionID string, quantity int64) error {
	f.calls = append(f.calls, seatSyncCall{id: subscriptionID, qty: quantity})
	return f.err
}

// webhookShapedUpdater wraps fakeSeatUpdater and simulates a webhook landing
// mid-tick: before returning success from UpdateSubscriptionQuantity, it
// writes a webhook-shaped version of the subscription row (a different
// Status and PriceID) via UpsertSubscription, exactly as
// webhook_apply.go's applySubscriptionUpsert would if a
// customer.subscription.updated event were applied concurrently. Used to
// prove seatSyncSubscription's post-Stripe local write does not clobber
// that concurrent write.
type webhookShapedUpdater struct {
	fakeSeatUpdater
	s       *Server
	webhook billing.Subscription
}

func (f *webhookShapedUpdater) UpdateSubscriptionQuantity(ctx context.Context, subscriptionID string, quantity int64) error {
	if err := f.s.billingStore.UpsertSubscription(ctx, f.webhook); err != nil {
		return err
	}
	return f.fakeSeatUpdater.UpdateSubscriptionQuantity(ctx, subscriptionID, quantity)
}

// fakeOrgMemberCount overrides only CountByOrg, so a test can force a seat
// count (or a read error) the real store would never produce -- e.g. zero to
// exercise the floor-of-1 rule, or a non-nil err to exercise #203's
// skip-on-error path -- without seeding actual org_members rows.
type fakeOrgMemberCount struct {
	registry.OrgMemberStore
	count int
	err   error
}

func (f fakeOrgMemberCount) CountByOrg(context.Context, string) (int, error) { return f.count, f.err }

// newSeatSyncServer wires a Server over a fresh migrated DB with a personal
// user namespace ("seatuser") and an org namespace ("seatorg", owner seeded
// via org_members) -- enough for plans.ResolveOwner to classify both kinds,
// and for RecordAuditAs (s.sqlDB) to actually persist audit rows.
func newSeatSyncServer(t *testing.T) *Server {
	t.Helper()
	sqlDB := dbtest.Open(t)

	us := users.NewSQLiteStore(sqlDB)
	if err := us.Add(context.Background(), users.User{ULID: seatSyncOwnerULID, Handle: seatSyncUserHandle, CreatedAt: "t"}); err != nil {
		t.Fatalf("users.Add: %v", err)
	}

	ons := registry.NewOrgNamespaceSQLiteStore(sqlDB)
	if err := ons.Add(context.Background(), registry.OrgNamespace{
		Handle: seatSyncOrgHandle, GitHubOwner: seatSyncOrgHandle,
		CreatedByULID: seatSyncOwnerULID, CreatedAt: "t",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	oms := registry.NewOrgMemberSQLiteStore(sqlDB)
	if err := oms.SeedOwner(context.Background(), seatSyncOrgHandle, seatSyncOwnerULID, "t"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}

	return &Server{
		sqlDB:        sqlDB,
		plans:        plans.New(sqlDB),
		billingStore: billing.NewStore(sqlDB),
		orgMembers:   oms,
	}
}

// addOrgMembers inserts count-1 additional members into seatorg (the owner
// seeded by newSeatSyncServer already counts as one), so CountByOrg(seatorg)
// == count.
func addOrgMembers(t *testing.T, s *Server, count int) {
	t.Helper()
	for i := 1; i < count; i++ {
		ulid := "01J00000000000000000MEM" + string(rune('0'+i))
		if err := s.orgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: seatSyncOrgHandle, UserULID: ulid, Role: "member", CreatedAt: "t",
		}); err != nil {
			t.Fatalf("orgMembers.Upsert(%d): %v", i, err)
		}
	}
}

func seatAuditRows(t *testing.T, s *Server) []string {
	t.Helper()
	return auditArgsFor(t, s, "billing.seats_synced")
}

// TestSeatSyncCorrectsDriftUp proves an org whose member count grew past its
// subscription's stored quantity gets its Stripe quantity (and local row)
// bumped, with exactly one audit row recording the change.
func TestSeatSyncCorrectsDriftUp(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	addOrgMembers(t, s, 3) // owner + 2 more = 3 members
	ctx := context.Background()

	sub := billing.Subscription{ID: "sub_up", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 1 || upd.calls[0] != (seatSyncCall{id: "sub_up", qty: 3}) {
		t.Fatalf("Stripe calls = %+v; want one call for quantity 3", upd.calls)
	}
	got, err := s.billingStore.Subscription(ctx, "sub_up")
	if err != nil || got == nil || got.Quantity != 3 {
		t.Fatalf("local row after sync = %+v, %v; want quantity 3", got, err)
	}
	if rows := seatAuditRows(t, s); len(rows) != 1 {
		t.Fatalf("audit rows = %d; want exactly 1: %v", len(rows), rows)
	}
}

// TestSeatSyncCorrectsDriftDown mirrors the up case for a shrinking org.
func TestSeatSyncCorrectsDriftDown(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	// Only the seeded owner remains: CountByOrg == 1.
	ctx := context.Background()

	sub := billing.Subscription{ID: "sub_down", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 5}
	if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 1 || upd.calls[0] != (seatSyncCall{id: "sub_down", qty: 1}) {
		t.Fatalf("Stripe calls = %+v; want one call for quantity 1", upd.calls)
	}
	got, err := s.billingStore.Subscription(ctx, "sub_down")
	if err != nil || got == nil || got.Quantity != 1 {
		t.Fatalf("local row after sync = %+v, %v; want quantity 1", got, err)
	}
	if rows := seatAuditRows(t, s); len(rows) != 1 {
		t.Fatalf("audit rows = %d; want exactly 1: %v", len(rows), rows)
	}
}

// TestSeatSyncDoesNotClobberConcurrentWebhookWrite proves the fix for the
// stale-row-upsert bug: a webhook landing mid-tick (including one triggered
// by this tick's own Stripe update) writes status/price_id concurrently, and
// seatSyncSubscription's local write must not revert them -- only quantity
// and updated_at should move.
func TestSeatSyncDoesNotClobberConcurrentWebhookWrite(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()
	addOrgMembers(t, s, 3) // owner + 2 more = 3 members

	sub := billing.Subscription{ID: "sub_webhook_race", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	// The webhook-shaped write that lands mid-tick, simulating a concurrent
	// customer.subscription.updated event (e.g. a plan change or a payment
	// failure) applied via the same full-row UpsertSubscription webhook_apply.go
	// uses.
	webhookWrite := billing.Subscription{
		ID: sub.ID, Namespace: sub.Namespace,
		Status: "past_due", PriceID: "price_2", Quantity: sub.Quantity,
	}
	upd := &webhookShapedUpdater{s: s, webhook: webhookWrite}

	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 1 || upd.calls[0] != (seatSyncCall{id: "sub_webhook_race", qty: 3}) {
		t.Fatalf("Stripe calls = %+v; want one call for quantity 3", upd.calls)
	}

	got, err := s.billingStore.Subscription(ctx, "sub_webhook_race")
	if err != nil || got == nil {
		t.Fatalf("Subscription lookup after sync = %+v, %v", got, err)
	}
	if got.Status != "past_due" {
		t.Errorf("Status = %q; want %q (the concurrent webhook write must survive)", got.Status, "past_due")
	}
	if got.PriceID != "price_2" {
		t.Errorf("PriceID = %q; want %q (the concurrent webhook write must survive)", got.PriceID, "price_2")
	}
	if got.Quantity != 3 {
		t.Errorf("Quantity = %d; want 3 (the seat-sync quantity update must still apply)", got.Quantity)
	}
}

// TestSeatSyncEqualCountNoop proves a subscription already at the right
// quantity makes zero Stripe calls and writes no audit row.
func TestSeatSyncEqualCountNoop(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()

	sub := billing.Subscription{ID: "sub_noop", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 0 {
		t.Fatalf("Stripe calls = %+v; want zero calls when quantity already matches", upd.calls)
	}
	if rows := seatAuditRows(t, s); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want zero: %v", len(rows), rows)
	}
}

// TestSeatSyncSkipsPersonalNamespace proves a personal (user) namespace is
// never touched, even if its stored quantity is somehow not 1.
func TestSeatSyncSkipsPersonalNamespace(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()

	sub := billing.Subscription{ID: "sub_personal", Namespace: seatSyncUserHandle, Status: "active", PriceID: "price_1", Quantity: 4}
	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 0 {
		t.Fatalf("Stripe calls = %+v; want zero calls for a personal namespace", upd.calls)
	}
	if rows := seatAuditRows(t, s); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want zero", len(rows))
	}
}

// TestSeatSyncSkipsManualGrant proves a namespace with a manual plan grant
// (managed_by=manual -- e.g. a comped account) is never synced, regardless of
// quantity drift.
func TestSeatSyncSkipsManualGrant(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()
	addOrgMembers(t, s, 5)

	if err := s.plans.Set(ctx, seatSyncOrgHandle, plans.TierMax); err != nil {
		t.Fatalf("plans.Set(manual): %v", err)
	}

	sub := billing.Subscription{ID: "sub_manual", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 0 {
		t.Fatalf("Stripe calls = %+v; want zero calls for a manual grant", upd.calls)
	}
	if rows := seatAuditRows(t, s); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want zero", len(rows))
	}
}

// TestSeatSyncSkipsCanceled proves a canceled subscription is never synced
// even with drastic member-count drift.
func TestSeatSyncSkipsCanceled(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()
	addOrgMembers(t, s, 5)

	sub := billing.Subscription{ID: "sub_canceled", Namespace: seatSyncOrgHandle, Status: "canceled", PriceID: "price_1", Quantity: 1}
	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 0 {
		t.Fatalf("Stripe calls = %+v; want zero calls for a canceled subscription", upd.calls)
	}
}

// TestSeatSyncSkipsUnpaid mirrors the canceled case for unpaid.
func TestSeatSyncSkipsUnpaid(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()
	addOrgMembers(t, s, 5)

	sub := billing.Subscription{ID: "sub_unpaid", Namespace: seatSyncOrgHandle, Status: "unpaid", PriceID: "price_1", Quantity: 1}
	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 0 {
		t.Fatalf("Stripe calls = %+v; want zero calls for an unpaid subscription", upd.calls)
	}
}

// TestSeatSyncStripeErrorLeavesLocalRowUnchanged proves a failed Stripe call
// leaves the local row untouched and writes no audit row, and that a
// subsequent successful run (as the next tick would perform) then corrects
// it -- the retry story the design doc promises ("on Stripe error: log warn,
// continue; next tick retries").
func TestSeatSyncStripeErrorLeavesLocalRowUnchanged(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()
	addOrgMembers(t, s, 3)

	sub := billing.Subscription{ID: "sub_err", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	failing := &fakeSeatUpdater{err: errors.New("stripe: unavailable")}
	s.seatSyncSubscription(ctx, failing, sub)

	got, err := s.billingStore.Subscription(ctx, "sub_err")
	if err != nil || got == nil || got.Quantity != 1 {
		t.Fatalf("local row after failed sync = %+v, %v; want unchanged quantity 1", got, err)
	}
	if rows := seatAuditRows(t, s); len(rows) != 0 {
		t.Fatalf("audit rows after failed sync = %d; want zero", len(rows))
	}

	// Next tick: same stale row (Quantity still 1, exactly as re-read from
	// ListSubscriptions would return), now against a succeeding updater.
	succeeding := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, succeeding, *got)

	if len(succeeding.calls) != 1 || succeeding.calls[0].qty != 3 {
		t.Fatalf("retry Stripe calls = %+v; want one call for quantity 3", succeeding.calls)
	}
	got, err = s.billingStore.Subscription(ctx, "sub_err")
	if err != nil || got == nil || got.Quantity != 3 {
		t.Fatalf("local row after retry = %+v, %v; want quantity 3", got, err)
	}
	if rows := seatAuditRows(t, s); len(rows) != 1 {
		t.Fatalf("audit rows after retry = %d; want exactly 1", len(rows))
	}
}

// TestSeatSyncFloorOfOne proves a zero member count (should never happen
// against the real store, since an org always has its owner, but defended
// against here via a stubbed count) never drives quantity below 1.
func TestSeatSyncFloorOfOne(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	s.orgMembers = fakeOrgMemberCount{OrgMemberStore: s.orgMembers, count: 0}
	ctx := context.Background()

	sub := billing.Subscription{ID: "sub_floor", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 3}
	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 1 || upd.calls[0].qty != 1 {
		t.Fatalf("Stripe calls = %+v; want one call flooring quantity to 1", upd.calls)
	}
}

// TestSeatSyncSkipsOnCountByOrgError is the regression test for #203: before
// the fix, CountByOrg swallowed a DB error into 0, which floored to 1 and (if
// that differed from the stored quantity) drove a real Stripe call treating a
// transient read failure as a genuinely empty org. With the error surfaced,
// seatSyncSubscription must skip the subscription entirely -- no Stripe call,
// no local write, no audit row -- and leave it for the next tick to retry.
func TestSeatSyncSkipsOnCountByOrgError(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	addOrgMembers(t, s, 3) // owner + 2 more = 3 members, so a real count would drift
	s.orgMembers = fakeOrgMemberCount{OrgMemberStore: s.orgMembers, err: errors.New("db: injected failure")}
	ctx := context.Background()

	sub := billing.Subscription{ID: "sub_count_err", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	upd := &fakeSeatUpdater{}
	s.seatSyncSubscription(ctx, upd, sub)

	if len(upd.calls) != 0 {
		t.Fatalf("Stripe calls = %+v; want zero calls when CountByOrg errors", upd.calls)
	}
	got, err := s.billingStore.Subscription(ctx, "sub_count_err")
	if err != nil || got == nil || got.Quantity != 1 {
		t.Fatalf("local row after CountByOrg error = %+v, %v; want unchanged quantity 1", got, err)
	}
	if rows := seatAuditRows(t, s); len(rows) != 0 {
		t.Fatalf("audit rows after CountByOrg error = %d; want zero", len(rows))
	}
}

// TestSeatSyncOnceWithUpdater_MultipleSubscriptions is the ListSubscriptions
// integration smoke test: two orgs, one drifted and one already correct, in
// a single seatSyncOnceWithUpdater pass.
func TestSeatSyncOnceWithUpdater_MultipleSubscriptions(t *testing.T) {
	t.Parallel()
	s := newSeatSyncServer(t)
	ctx := context.Background()
	addOrgMembers(t, s, 2) // owner + 1 = 2

	drifted := billing.Subscription{ID: "sub_a", Namespace: seatSyncOrgHandle, Status: "active", PriceID: "price_1", Quantity: 1}
	current := billing.Subscription{ID: "sub_b", Namespace: seatSyncUserHandle, Status: "trialing", PriceID: "price_1", Quantity: 1}
	for _, sub := range []billing.Subscription{drifted, current} {
		if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
			t.Fatalf("seed subscription %s: %v", sub.ID, err)
		}
	}

	upd := &fakeSeatUpdater{}
	s.seatSyncOnceWithUpdater(ctx, upd)

	if len(upd.calls) != 1 || upd.calls[0] != (seatSyncCall{id: "sub_a", qty: 2}) {
		t.Fatalf("Stripe calls = %+v; want exactly one call for sub_a quantity 2", upd.calls)
	}
}
