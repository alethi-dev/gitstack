package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// billingSweepTestServer wires a Server with a real plans store, billing
// store, and admin-audit DB over a fresh migrated database. Tests seed
// account_plans / billing_subscriptions rows directly through the returned
// stores before calling billingSweepOnce.
func billingSweepTestServer(t *testing.T) (*Server, *billing.Store, *plans.Store, *sql.DB) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	billingStore := billing.NewStore(sqlDB)
	planStore := plans.New(sqlDB)

	s := &Server{}
	s.WithAdminDB(sqlDB)
	s.WithBillingStore(billingStore)
	s.WithPlans(planStore)
	return s, billingStore, planStore, sqlDB
}

// seedUser inserts a user row so plans.ResolveOwner(handle) resolves.
func seedUser(t *testing.T, sqlDB *sql.DB, ulid, handle string) {
	t.Helper()
	if err := db.New(sqlDB).InsertUser(context.Background(), db.InsertUserParams{ULID: ulid, Handle: handle, CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser(%s): %v", handle, err)
	}
}

// seedExpiredSubscription creates a billing_subscriptions row for ns and sets
// its grace deadline to until (in the past, for an expired row, or the future
// for an unexpired one).
func seedSubscriptionWithGrace(t *testing.T, store *billing.Store, subID, ns string, until time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := store.UpsertSubscription(ctx, billing.Subscription{
		ID: subID, Namespace: ns, Status: "past_due", PriceID: "price_pro_monthly", Quantity: 1,
	}); err != nil {
		t.Fatalf("UpsertSubscription(%s): %v", subID, err)
	}
	if err := store.SetGrace(ctx, subID, until); err != nil {
		t.Fatalf("SetGrace(%s): %v", subID, err)
	}
}

func adminAuditRows(t *testing.T, sqlDB *sql.DB) []db.AdminAudit {
	t.Helper()
	rows, err := db.New(sqlDB).ListAdminAudit(context.Background(), db.ListAdminAuditParams{Lim: 50})
	if err != nil {
		t.Fatalf("ListAdminAudit: %v", err)
	}
	return rows
}

func TestBillingSweepOnceDropsExpiredGraceStripeManagedRow(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000ACME0", "acme")
	if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_acme", "acme", expired)

	s.billingSweepOnce(ctx)

	tier, managedBy, exists, err := planStore.Info(ctx, "acme")
	if err != nil || tier != plans.TierFree || managedBy != plans.ManagedStripe || !exists {
		t.Fatalf("Info(acme) = %q, %q, %v, %v; want free/stripe/true", tier, managedBy, exists, err)
	}
	// The expired marker stays: it keeps sub_acme out of the pro-granting
	// set until invoice.paid clears it (billing.grantsPro).
	sub, err := billingStore.Subscription(ctx, "sub_acme")
	if err != nil || sub == nil || !sub.GraceUntil.Equal(expired.Truncate(time.Second)) {
		t.Fatalf("Subscription(sub_acme).GraceUntil = %v, %v; want the expired marker kept", sub, err)
	}

	rows := adminAuditRows(t, sqlDB)
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d; want exactly 1", len(rows))
	}
	row := rows[0]
	if row.ActorUlid != "stripe-sweeper" || row.Action != "plan.grace_expired" || row.TargetType != "namespace" || row.TargetID != "acme" {
		t.Fatalf("audit row = %+v; want actor stripe-sweeper, action plan.grace_expired, target namespace/acme", row)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(row.Args), &args); err != nil {
		t.Fatalf("unmarshal audit args: %v", err)
	}
	if args["subscription"] != "sub_acme" {
		t.Errorf("audit args[subscription] = %q; want sub_acme", args["subscription"])
	}
	if args["grace_until"] != expired.Format(time.RFC3339) {
		t.Errorf("audit args[grace_until] = %q; want %q", args["grace_until"], expired.Format(time.RFC3339))
	}
}

func TestBillingSweepOnceSkipsManuallyManagedTier(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000MANL0", "compedns")
	if err := planStore.Set(ctx, "compedns", plans.TierMax); err != nil { // Set always writes managed=manual
		t.Fatalf("Set: %v", err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_manual", "compedns", expired)

	s.billingSweepOnce(ctx)

	tier, managedBy, exists, err := planStore.Info(ctx, "compedns")
	if err != nil || tier != plans.TierMax || managedBy != plans.ManagedManual || !exists {
		t.Fatalf("Info(compedns) = %q, %q, %v, %v; want max/manual/true (untouched)", tier, managedBy, exists, err)
	}
	sub, err := billingStore.Subscription(ctx, "sub_manual")
	if err != nil || sub == nil || !sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription(sub_manual).GraceUntil = %v, %v; want cleared even though tier is untouched", sub, err)
	}
	if rows := adminAuditRows(t, sqlDB); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want 0 (manual grants are not audited by the sweeper)", len(rows))
	}
}

func TestBillingSweepOnceLeavesUnexpiredGraceUntouched(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000FUTR0", "notyet")
	if err := planStore.SetManaged(ctx, "notyet", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	future := time.Now().UTC().Add(time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_future", "notyet", future)

	s.billingSweepOnce(ctx)

	tier, managedBy, _, err := planStore.Info(ctx, "notyet")
	if err != nil || tier != plans.TierPro || managedBy != plans.ManagedStripe {
		t.Fatalf("Info(notyet) = %q, %q, %v; want pro/stripe (untouched)", tier, managedBy, err)
	}
	sub, err := billingStore.Subscription(ctx, "sub_future")
	if err != nil || sub == nil || sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription(sub_future).GraceUntil = %v, %v; want still set (not yet expired)", sub, err)
	}
	if rows := adminAuditRows(t, sqlDB); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want 0", len(rows))
	}
}

func TestBillingSweepOnceAlreadyFreeIsANoOp(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000FREE0", "alreadyfree")
	if err := planStore.SetManaged(ctx, "alreadyfree", plans.TierFree, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_free", "alreadyfree", expired)

	s.billingSweepOnce(ctx)

	sub, err := billingStore.Subscription(ctx, "sub_free")
	if err != nil || sub == nil || sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription(sub_free).GraceUntil = %v, %v; want the expired marker kept", sub, err)
	}
	if tier, _, _, _ := planStore.Info(ctx, "alreadyfree"); tier != plans.TierFree {
		t.Fatalf("tier = %q; want free untouched", tier)
	}
	if rows := adminAuditRows(t, sqlDB); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want 0 (no tier write means no audit noise)", len(rows))
	}
}

// TestBillingSweepOnceCrashStateIsIndistinguishableFromAlreadyFree pins the
// fix for R389/01KXTNYH: a subscription seeded as already free (as if a
// prior sweep already demoted it) is
// bit-for-bit the same state as an account that was already free before
// its grace window even started counting down. The fix audits at
// SetManaged time, inside the call that performs the demotion, rather
// than inferring from this ambiguous state after the fact -- so this
// scenario must keep producing zero audit rows across any number of
// further sweeps.
func TestBillingSweepOnceCrashStateIsIndistinguishableFromAlreadyFree(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000CRSH0", "crashcase")
	if err := planStore.SetManaged(ctx, "crashcase", plans.TierFree, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_crash", "crashcase", expired)

	s.billingSweepOnce(ctx)
	s.billingSweepOnce(ctx)

	if rows := adminAuditRows(t, sqlDB); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want 0 (cannot prove this state came from an unaudited demotion vs. a pre-existing free account)", len(rows))
	}
}

func TestBillingSweepOnceVanishedNamespaceClearsGraceAndContinues(t *testing.T) {
	t.Parallel()
	s, billingStore, _, _ := billingSweepTestServer(t)
	ctx := context.Background()
	// No user or org row for "ghost" -- ResolveOwner returns ErrNamespaceNotFound.
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_ghost", "ghost", expired)

	s.billingSweepOnce(ctx) // must not panic

	sub, err := billingStore.Subscription(ctx, "sub_ghost")
	if err != nil || sub == nil || !sub.GraceUntil.IsZero() {
		t.Fatalf("Subscription(sub_ghost).GraceUntil = %v, %v; want cleared", sub, err)
	}
}

// TestBillingSweepOnceSecondRunIsIdempotent proves a second sweep pass over
// the same data does not re-fire the tier write or write a duplicate audit
// row: the row still surfaces (its expired marker is kept), but the second
// pass finds the stored tier already free and does nothing.
func TestBillingSweepOnceSecondRunIsIdempotent(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000TWCE0", "twice")
	if err := planStore.SetManaged(ctx, "twice", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_twice", "twice", expired)

	s.billingSweepOnce(ctx)
	s.billingSweepOnce(ctx)

	tier, _, _, err := planStore.Info(ctx, "twice")
	if err != nil || tier != plans.TierFree {
		t.Fatalf("Info(twice) tier = %q, %v; want free", tier, err)
	}
	if rows := adminAuditRows(t, sqlDB); len(rows) != 1 {
		t.Fatalf("audit rows after two sweeps = %d; want exactly 1 (no duplicate)", len(rows))
	}
}

// TestStartBillingSweepRunsLeadingSweepImmediately proves the sweeper does
// not wait a full billingSweepInterval (10 minutes) for its first pass: a
// server that booted after a namespace's grace deadline already passed must
// correct the stored tier right away, not on the next tick.
func TestStartBillingSweepRunsLeadingSweepImmediately(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seedUser(t, sqlDB, "01J0000000000000000000BOOT0", "bootcase")
	if err := planStore.SetManaged(ctx, "bootcase", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	seedSubscriptionWithGrace(t, billingStore, "sub_boot", "bootcase", expired)

	s.WithJobs(jobs.NewLocal())
	s.StartBillingSweep(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for {
		tier, _, _, err := planStore.Info(ctx, "bootcase")
		if err != nil {
			t.Fatalf("Info(bootcase): %v", err)
		}
		if tier == plans.TierFree {
			return // leading run fired without waiting for a 10-minute tick
		}
		if time.Now().After(deadline) {
			t.Fatalf("tier still %q after 2s; StartBillingSweep did not run a leading sweep", tier)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestBillingSweepFiresPlanChangedOnDemotion pins the sweep-side half of the
// #244 invalidation contract: a real grace-expiry demotion (SetManaged to
// free) must fire the planChanged sink with the owner handle so the API-rate
// entitlements cache drops any stale pro-shaped budget right away instead of
// after a TTL.
func TestBillingSweepFiresPlanChangedOnDemotion(t *testing.T) {
	t.Parallel()
	_, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000DEMO0", "demoted")
	if err := planStore.SetManaged(ctx, "demoted", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	seedSubscriptionWithGrace(t, billingStore, "sub_demo", "demoted", time.Now().UTC().Add(-time.Hour))

	var changed []string
	noopAudit := func(context.Context, string, string, string, string, map[string]any) {}
	billingSweepOnceWith(ctx, billingStore, planStore, noopAudit, func(handle string) { changed = append(changed, handle) }, nil)

	if tier, _, _, err := planStore.Info(ctx, "demoted"); err != nil || tier != plans.TierFree {
		t.Fatalf("Info(demoted) tier = %q, %v; want free", tier, err)
	}
	if len(changed) != 1 || changed[0] != "demoted" {
		t.Fatalf("plan-changed calls = %v; want exactly [demoted]", changed)
	}
}

// TestBillingSweepFiresPlanChangedOnManualCompGraceClear pins the sweep's
// manual-comp branch (R636/01KZ): clearing an EXPIRED grace row restores a
// manually-comped tier's effective answer (the resolver's defensive branch
// stops overriding it with free), so even though the stored tier is
// untouched, the sink must fire to drop any cached free-shaped budget.
func TestBillingSweepFiresPlanChangedOnManualCompGraceClear(t *testing.T) {
	t.Parallel()
	_, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000COMP0", "compedns")
	if err := planStore.Set(ctx, "compedns", plans.TierMax); err != nil { // Set always writes managed=manual
		t.Fatalf("Set: %v", err)
	}
	seedSubscriptionWithGrace(t, billingStore, "sub_comp", "compedns", time.Now().UTC().Add(-time.Hour))

	var changed []string
	billingSweepOnceWith(ctx, billingStore, planStore, nil, func(handle string) { changed = append(changed, handle) }, nil)

	if tier, managedBy, _, err := planStore.Info(ctx, "compedns"); err != nil || tier != plans.TierMax || managedBy != plans.ManagedManual {
		t.Fatalf("Info(compedns) = %q, %q, %v; want max/manual (untouched)", tier, managedBy, err)
	}
	if len(changed) != 1 || changed[0] != "compedns" {
		t.Fatalf("plan-changed calls = %v; want exactly [compedns] despite no tier write", changed)
	}
}

// TestBillingSweepNoPlanChangedOnAlreadyFreeOrVanished pins the branches
// that must NOT fire the sink: an already-free row changes no effective
// answer (free before, free after), and a vanished namespace has no
// plan-owner handle to invalidate by. The vanished namespace's marker is
// cleared (nothing will ever read it); the already-free one's is kept.
func TestBillingSweepNoPlanChangedOnAlreadyFreeOrVanished(t *testing.T) {
	t.Parallel()
	_, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000NOPE0", "alreadyfree")
	if err := planStore.SetManaged(ctx, "alreadyfree", plans.TierFree, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	seedSubscriptionWithGrace(t, billingStore, "sub_afree", "alreadyfree", time.Now().UTC().Add(-time.Hour))
	// No user or org row for "ghost" -- ResolveOwner returns ErrNamespaceNotFound.
	seedSubscriptionWithGrace(t, billingStore, "sub_gone", "ghost", time.Now().UTC().Add(-time.Hour))

	var changed []string
	billingSweepOnceWith(ctx, billingStore, planStore, nil, func(handle string) { changed = append(changed, handle) }, nil)

	if len(changed) != 0 {
		t.Fatalf("plan-changed calls = %v; want none for already-free and vanished rows", changed)
	}
	for subID, wantCleared := range map[string]bool{"sub_afree": false, "sub_gone": true} {
		sub, err := billingStore.Subscription(ctx, subID)
		if err != nil || sub == nil || sub.GraceUntil.IsZero() != wantCleared {
			t.Fatalf("Subscription(%s).GraceUntil = %v, %v; want cleared = %v", subID, sub, err, wantCleared)
		}
	}
}

// fakeSweepPlanReader is a scriptable sweepPlanReader (mirrors fakePlanWriter
// in webhook_apply_test.go): lets billingSweepRow tests force a transient
// ResolveOwner/Info error without a real DB (R389/01KXTNYX).
type fakeSweepPlanReader struct {
	resolveErr error
	infoErr    error
	owner      plans.Owner
	tier       plans.Tier
	managedBy  string
	exists     bool
}

func (f *fakeSweepPlanReader) ResolveOwner(ctx context.Context, ns string) (plans.Owner, error) {
	if f.resolveErr != nil {
		return plans.Owner{}, f.resolveErr
	}
	return f.owner, nil
}

func (f *fakeSweepPlanReader) Info(ctx context.Context, key string) (plans.Tier, string, bool, error) {
	if f.infoErr != nil {
		return "", "", false, f.infoErr
	}
	return f.tier, f.managedBy, f.exists, nil
}

func (f *fakeSweepPlanReader) SetManaged(ctx context.Context, key string, tier plans.Tier, managedBy string) error {
	return fmt.Errorf("SetManaged should not be called on a transient-error skip")
}

// fakeSweepGraceStore is a scriptable sweepGraceStore for billingSweepRow
// tests; GraceExpired is unused by billingSweepRow directly but is required
// to satisfy the interface.
type fakeSweepGraceStore struct{ clearCalls int }

func (f *fakeSweepGraceStore) GraceExpired(ctx context.Context, now time.Time) ([]billing.Subscription, error) {
	return nil, nil
}

func (f *fakeSweepGraceStore) ClearGrace(ctx context.Context, subID string) error {
	f.clearCalls++
	return nil
}

func (f *fakeSweepGraceStore) NamespaceTier(ctx context.Context, ns string, now time.Time) (plans.Tier, error) {
	return plans.TierFree, nil
}

// TestBillingSweepRowResolveOwnerTransientErrorSkipsWithoutWrites pins
// R389/01KXTNYX: a generic (non-ErrNamespaceNotFound) ResolveOwner error must
// skip the row entirely -- no ClearGrace, no SetManaged -- rather than being
// mistaken for the vanished-namespace case.
func TestBillingSweepRowResolveOwnerTransientErrorSkipsWithoutWrites(t *testing.T) {
	t.Parallel()
	bs := &fakeSweepGraceStore{}
	pr := &fakeSweepPlanReader{resolveErr: errors.New("db down")}
	sub := billing.Subscription{ID: "sub_x", Namespace: "acme", GraceUntil: time.Now().Add(-time.Hour)}
	billingSweepRow(context.Background(), bs, pr, nil, nil, nil, sub)
	if bs.clearCalls != 0 {
		t.Errorf("ClearGrace called %d times; want 0 on a transient ResolveOwner error", bs.clearCalls)
	}
}

// TestBillingSweepRowInfoTransientErrorSkipsWithoutWrites pins R389/01KXTNYX:
// a transient Info error must skip the row entirely -- no ClearGrace, no
// SetManaged.
func TestBillingSweepRowInfoTransientErrorSkipsWithoutWrites(t *testing.T) {
	t.Parallel()
	bs := &fakeSweepGraceStore{}
	pr := &fakeSweepPlanReader{owner: plans.Owner{Handle: "acme", Kind: "user"}, infoErr: errors.New("db down")}
	sub := billing.Subscription{ID: "sub_x", Namespace: "acme", GraceUntil: time.Now().Add(-time.Hour)}
	billingSweepRow(context.Background(), bs, pr, nil, nil, nil, sub)
	if bs.clearCalls != 0 {
		t.Errorf("ClearGrace called %d times; want 0 on a transient Info error", bs.clearCalls)
	}
}

// An expired grace window demotes only when nothing else still grants pro:
// the tier is recomputed across all of the namespace's subscriptions on its
// current customer, with the expired one out of the pro-granting set. A
// live sibling (a second subscription created in the Stripe dashboard, say)
// keeps the namespace on pro; alone, the expired one takes it to free as
// before. A sibling on another customer does not count.
func TestBillingSweepRecomputesAcrossSubscriptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sibling   *billing.Subscription
		wantTier  plans.Tier
		wantAudit int
	}{
		{"expired grace plus an active sibling stays pro",
			&billing.Subscription{ID: "sub_live", Status: "active", CustomerID: "cus_acme"}, plans.TierPro, 0},
		{"expired grace alone goes free", nil, plans.TierFree, 1},
		{"sibling on another customer does not hold pro",
			&billing.Subscription{ID: "sub_other", Status: "active", CustomerID: "cus_old"}, plans.TierFree, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
			ctx := context.Background()
			seedUser(t, sqlDB, "01J0000000000000000000SIBL0", "acme")
			if err := billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_acme"}); err != nil {
				t.Fatal(err)
			}
			if err := planStore.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
				t.Fatal(err)
			}
			seedSubscriptionWithGrace(t, billingStore, "sub_expired", "acme", time.Now().UTC().Add(-time.Hour))
			if tc.sibling != nil {
				sib := *tc.sibling
				sib.Namespace, sib.PriceID, sib.Quantity = "acme", "price_pro_monthly", 1
				if err := billingStore.UpsertSubscription(ctx, sib); err != nil {
					t.Fatal(err)
				}
			}

			s.billingSweepOnce(ctx)
			s.billingSweepOnce(ctx) // idempotent over the kept marker

			if tier, _, _, _ := planStore.Info(ctx, "acme"); tier != tc.wantTier {
				t.Errorf("tier = %q; want %q", tier, tc.wantTier)
			}
			if rows := adminAuditRows(t, sqlDB); len(rows) != tc.wantAudit {
				t.Errorf("audit rows = %d; want %d", len(rows), tc.wantAudit)
			}
		})
	}
}

// The manual-row skip still holds with a live sibling around: a comp is
// never rewritten, whatever the subscriptions say.
func TestBillingSweepManualSkipHoldsWithSibling(t *testing.T) {
	t.Parallel()
	s, billingStore, planStore, sqlDB := billingSweepTestServer(t)
	ctx := context.Background()
	seedUser(t, sqlDB, "01J0000000000000000000MSIB0", "comped")
	if err := planStore.Set(ctx, "comped", plans.TierFree); err != nil { // manual freeze
		t.Fatal(err)
	}
	seedSubscriptionWithGrace(t, billingStore, "sub_expired", "comped", time.Now().UTC().Add(-time.Hour))
	if err := billingStore.UpsertSubscription(ctx, billing.Subscription{ID: "sub_live", Namespace: "comped", Status: "active", PriceID: "price_pro_monthly", Quantity: 1}); err != nil {
		t.Fatal(err)
	}

	s.billingSweepOnce(ctx)

	if tier, managedBy, _, _ := planStore.Info(ctx, "comped"); tier != plans.TierFree || managedBy != plans.ManagedManual {
		t.Fatalf("Info(comped) = %q/%q; want free/manual untouched", tier, managedBy)
	}
	if rows := adminAuditRows(t, sqlDB); len(rows) != 0 {
		t.Fatalf("audit rows = %d; want 0", len(rows))
	}
}
