package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestStartPortal_NoBillingStore asserts an unwired billing store degrades
// to ErrNoBillingCustomer rather than panicking.
func TestStartPortal_NoBillingStore(t *testing.T) {
	t.Parallel()
	s := &Server{billing: billing.NewClient(config.StripeConfig{SecretKey: "sk_test_123"})}
	_, err := s.StartPortal(context.Background(), "alice", "https://example.com/settings/billing")
	if !errors.Is(err, billing.ErrNoBillingCustomer) {
		t.Fatalf("err = %v; want billing.ErrNoBillingCustomer", err)
	}
}

// TestStartPortal_BillingDisabled asserts a billing store wired without an
// enabled Stripe client also degrades to ErrNoBillingCustomer -- there is no
// portal to open when Stripe itself is unconfigured.
func TestStartPortal_BillingDisabled(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	s := &Server{
		billing:      billing.NewClient(config.StripeConfig{}), // no secret key -> disabled
		billingStore: billing.NewStore(sqlDB),
	}
	_, err := s.StartPortal(context.Background(), "alice", "https://example.com/settings/billing")
	if !errors.Is(err, billing.ErrNoBillingCustomer) {
		t.Fatalf("err = %v; want billing.ErrNoBillingCustomer", err)
	}
}

// TestStartPortal_NoCustomer asserts a namespace that has never checked out
// (no billing_customers row) gets ErrNoBillingCustomer rather than an
// attempted Stripe call.
func TestStartPortal_NoCustomer(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	s := &Server{
		billing:      billing.NewClient(config.StripeConfig{SecretKey: "sk_test_123"}),
		billingStore: billing.NewStore(sqlDB),
	}
	_, err := s.StartPortal(context.Background(), "alice", "https://example.com/settings/billing")
	if !errors.Is(err, billing.ErrNoBillingCustomer) {
		t.Fatalf("err = %v; want billing.ErrNoBillingCustomer", err)
	}
}

// TestBillingState_Defaults asserts an entirely unwired server (no resolver,
// plans, billing store, or org stores) renders the free/manual/personal
// default rather than panicking on nil dependencies.
func TestBillingState_Defaults(t *testing.T) {
	t.Parallel()
	s := &Server{}
	got, err := s.BillingState(context.Background(), "alice")
	if err != nil {
		t.Fatalf("BillingState: %v", err)
	}
	want := struct {
		Tier      string
		ManagedBy string
		Seats     int
	}{"free", "manual", 1}
	if got.Tier != want.Tier || got.ManagedBy != want.ManagedBy || got.Seats != want.Seats {
		t.Fatalf("BillingState = %+v; want Tier=%s ManagedBy=%s Seats=%d", got, want.Tier, want.ManagedBy, want.Seats)
	}
	if got.InGrace || got.GraceEnds != "" || got.PeriodEnd != "" || got.HasCustomer {
		t.Errorf("BillingState = %+v; want zero grace/period/customer fields", got)
	}
}

// billingStateFixture builds a Server with a real (dbtest-backed) plans
// store, billing store, and org member/namespace stores seeded with an org
// "acme" of 3 members owned by user "alice". Callers set the plan row and
// billing customer/subscription rows they need.
func billingStateFixture(t *testing.T) (*Server, *db.Queries) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	ctx := context.Background()
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: "01J000000000000000000000A0", Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: "01J000000000000000000000A0", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	orgMembers := registry.NewOrgMemberPostgresStoreRW(sqlDB, sqlDB)
	for i, ulid := range []string{"01J000000000000000000000A0", "01J000000000000000000000B0", "01J000000000000000000000C0"} {
		if i == 0 {
			if err := orgMembers.SeedOwner(ctx, "acme", ulid, "t"); err != nil {
				t.Fatalf("SeedOwner: %v", err)
			}
			continue
		}
		if _, err := orgMembers.Insert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: ulid, Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
			t.Fatalf("Insert member: %v", err)
		}
	}
	planStore := plans.New(sqlDB)
	s := &Server{
		plans:         planStore,
		billingStore:  billing.NewStore(sqlDB),
		resolver:      billing.NewResolver(billing.NewStore(sqlDB), true),
		orgNamespaces: registry.NewOrgNamespacePostgresStoreRW(sqlDB, sqlDB),
		orgMembers:    orgMembers,
	}
	return s, q
}

// TestBillingState_StripeManagedOrg covers the pro-stripe-active state: an
// org plan row managed by Stripe, a seeded customer + subscription with a
// period end, and the org's real member count as Seats.
func TestBillingState_StripeManagedOrg(t *testing.T) {
	t.Parallel()
	s, _ := billingStateFixture(t)
	ctx := context.Background()
	if err := s.plans.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	if err := s.billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_1", CreatedByULID: "01J000000000000000000000A0"}); err != nil {
		t.Fatalf("UpsertCustomer: %v", err)
	}
	periodEnd := time.Date(2026, 7, 31, 0, 0, 0, 0, time.UTC)
	if err := s.billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_1", Namespace: "acme", Status: "active", PriceID: "price_1", Quantity: 3, CurrentPeriodEnd: periodEnd,
	}); err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}

	got, err := s.BillingState(ctx, "acme")
	if err != nil {
		t.Fatalf("BillingState: %v", err)
	}
	if got.Tier != "pro" || got.ManagedBy != "stripe" {
		t.Fatalf("Tier/ManagedBy = %q/%q; want pro/stripe", got.Tier, got.ManagedBy)
	}
	if got.Seats != 3 {
		t.Errorf("Seats = %d; want 3 (real member count)", got.Seats)
	}
	if !got.HasCustomer {
		t.Error("HasCustomer = false; want true")
	}
	if got.PeriodEnd != "July 31, 2026" {
		t.Errorf("PeriodEnd = %q; want %q", got.PeriodEnd, "July 31, 2026")
	}
	if got.InGrace {
		t.Error("InGrace = true; want false")
	}
}

// TestBillingState_ManualPlan covers the manual-managed state: an admin
// comp (managed_by=manual) must render as manual even though the tier is
// pro, and with no billing customer at all.
func TestBillingState_ManualPlan(t *testing.T) {
	t.Parallel()
	s, _ := billingStateFixture(t)
	ctx := context.Background()
	if err := s.plans.Set(ctx, "acme", plans.TierMax); err != nil { // Set() is always ManagedManual
		t.Fatalf("Set: %v", err)
	}

	got, err := s.BillingState(ctx, "acme")
	if err != nil {
		t.Fatalf("BillingState: %v", err)
	}
	if got.Tier != "max" || got.ManagedBy != "manual" {
		t.Fatalf("Tier/ManagedBy = %q/%q; want max/manual", got.Tier, got.ManagedBy)
	}
	if got.HasCustomer {
		t.Error("HasCustomer = true; want false (no checkout ever happened)")
	}
}

// TestBillingState_InGrace covers the payment-failure grace state: the
// resolver's Effective still reports the stored tier, but InGrace and
// GraceEnds surface for the warning strip.
func TestBillingState_InGrace(t *testing.T) {
	t.Parallel()
	s, _ := billingStateFixture(t)
	ctx := context.Background()
	if err := s.plans.SetManaged(ctx, "acme", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	// A fixed calendar date silently rots once the wall clock passes it: the
	// resolver reports InGrace only while time.Now() is before graceEnds. Pin
	// it a fixed span into the future so the grace window is always open, and
	// derive the expected display string from the same value.
	graceEnds := time.Now().AddDate(0, 0, 30).UTC()
	if err := s.billingStore.UpsertCustomer(ctx, billing.Customer{Namespace: "acme", StripeCustomerID: "cus_1", CreatedByULID: "01J000000000000000000000A0"}); err != nil {
		t.Fatalf("UpsertCustomer: %v", err)
	}
	if err := s.billingStore.UpsertSubscription(ctx, billing.Subscription{
		ID: "sub_1", Namespace: "acme", Status: "past_due", PriceID: "price_1", Quantity: 3, CustomerID: "cus_1",
	}); err != nil {
		t.Fatalf("UpsertSubscription: %v", err)
	}
	if err := s.billingStore.SetGrace(ctx, "sub_1", graceEnds); err != nil {
		t.Fatalf("SetGrace: %v", err)
	}

	got, err := s.BillingState(ctx, "acme")
	if err != nil {
		t.Fatalf("BillingState: %v", err)
	}
	if !got.InGrace {
		t.Fatal("InGrace = false; want true")
	}
	if want := graceEnds.Format(billingDateFormat); got.GraceEnds != want {
		t.Errorf("GraceEnds = %q; want %q", got.GraceEnds, want)
	}
	if got.Tier != "pro" {
		t.Errorf("Tier = %q; want pro (entitlements held during grace)", got.Tier)
	}
}

// TestBillingState_PersonalNamespaceSeatsOne asserts a personal (non-org)
// namespace always reports Seats=1, independent of the org fixture data.
func TestBillingState_PersonalNamespaceSeatsOne(t *testing.T) {
	t.Parallel()
	s, _ := billingStateFixture(t)
	got, err := s.BillingState(context.Background(), "alice")
	if err != nil {
		t.Fatalf("BillingState: %v", err)
	}
	if got.Seats != 1 {
		t.Errorf("Seats = %d; want 1 for a personal namespace", got.Seats)
	}
}
