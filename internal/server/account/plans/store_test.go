package plans_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := plans.New(dbtest.Open(t))

	// Unknown namespace defaults to free.
	if got, err := store.Tier(ctx, "alice"); err != nil || got != plans.TierFree {
		t.Fatalf("Tier(alice) = %q, %v; want free, nil", got, err)
	}

	// Set then read back.
	if err := store.Set(ctx, "alice", plans.TierPro); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, err := store.Tier(ctx, "alice"); err != nil || got != plans.TierPro {
		t.Fatalf("Tier(alice) = %q, %v; want pro, nil", got, err)
	}

	// Upsert overwrites.
	if err := store.Set(ctx, "alice", plans.TierMax); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, _ := store.Tier(ctx, "alice"); got != plans.TierMax {
		t.Fatalf("Tier(alice) after upsert = %q; want max", got)
	}
}

// Set always writes a manual, webhook-proof grant; SetManaged lets a caller
// (Stripe webhook processing) mark a row stripe-managed instead. Info
// reports both the tier and who manages it.
func TestManagedBy(t *testing.T) {
	ctx := context.Background()
	store := plans.New(dbtest.Open(t))

	// Missing row: free, manual, exists=false, no error.
	tier, managedBy, exists, err := store.Info(ctx, "alice")
	if err != nil || tier != plans.TierFree || managedBy != plans.ManagedManual || exists {
		t.Fatalf("Info(alice) = %q, %q, %v, %v; want free, manual, false, nil", tier, managedBy, exists, err)
	}

	// Set (the admin/gsadmin path) always writes manual.
	if err := store.Set(ctx, "alice", plans.TierPro); err != nil {
		t.Fatalf("Set: %v", err)
	}
	tier, managedBy, exists, err = store.Info(ctx, "alice")
	if err != nil || tier != plans.TierPro || managedBy != plans.ManagedManual || !exists {
		t.Fatalf("Info(alice) after Set = %q, %q, %v, %v; want pro, manual, true, nil", tier, managedBy, exists, err)
	}

	// SetManaged(stripe) marks the row stripe-managed.
	if err := store.SetManaged(ctx, "alice", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}
	tier, managedBy, exists, err = store.Info(ctx, "alice")
	if err != nil || tier != plans.TierPro || managedBy != plans.ManagedStripe || !exists {
		t.Fatalf("Info(alice) after SetManaged(stripe) = %q, %q, %v, %v; want pro, stripe, true, nil", tier, managedBy, exists, err)
	}

	// Set (manual) reasserts manual over a stripe-managed row (the admin
	// override path).
	if err := store.Set(ctx, "alice", plans.TierMax); err != nil {
		t.Fatalf("Set (override): %v", err)
	}
	tier, managedBy, exists, err = store.Info(ctx, "alice")
	if err != nil || tier != plans.TierMax || managedBy != plans.ManagedManual || !exists {
		t.Fatalf("Info(alice) after Set override = %q, %q, %v, %v; want max, manual, true, nil", tier, managedBy, exists, err)
	}
}

// ClearManual removes only manual rows: a staff-managed namespace goes back
// to "never written" (free, exists=false), while a Stripe-managed row and a
// missing row are left alone and report removed=false.
func TestClearManual(t *testing.T) {
	ctx := context.Background()
	store := plans.New(dbtest.Open(t))
	if err := store.Set(ctx, "frozen", plans.TierFree); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.SetManaged(ctx, "payer", plans.TierPro, plans.ManagedStripe); err != nil {
		t.Fatalf("SetManaged: %v", err)
	}

	for _, tc := range []struct {
		key         string
		wantRemoved bool
		wantExists  bool
		wantTier    plans.Tier
	}{
		{"frozen", true, false, plans.TierFree},
		{"payer", false, true, plans.TierPro},
		{"nobody", false, false, plans.TierFree},
	} {
		removed, err := store.ClearManual(ctx, tc.key)
		if err != nil || removed != tc.wantRemoved {
			t.Errorf("ClearManual(%s) = %v, %v; want %v, nil", tc.key, removed, err, tc.wantRemoved)
		}
		tier, _, exists, err := store.Info(ctx, tc.key)
		if err != nil || exists != tc.wantExists || tier != tc.wantTier {
			t.Errorf("Info(%s) after clear = %q, exists=%v, %v; want %q, exists=%v", tc.key, tier, exists, err, tc.wantTier, tc.wantExists)
		}
	}
}

func TestResolveOwner(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	store := plans.New(sqlDB)

	const ulidAlice = "01J000000000000000000000A0"
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}

	// A user namespace is owned by the user itself.
	owner, err := store.ResolveOwner(ctx, "alice")
	if err != nil {
		t.Fatalf("ResolveOwner(alice): %v", err)
	}
	if owner.Handle != "alice" || owner.Kind != "user" {
		t.Fatalf("owner = %+v; want alice/user", owner)
	}

	// An org namespace is its own billing identity: the plan key is the org
	// handle itself, never the creating user's.
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{
		Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "t",
	}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	owner, err = store.ResolveOwner(ctx, "acme")
	if err != nil {
		t.Fatalf("ResolveOwner(acme): %v", err)
	}
	if owner.Handle != "acme" || owner.Kind != "org" {
		t.Fatalf("owner = %+v; want acme/org (org resolves to itself)", owner)
	}

	// An unknown namespace is neither a user nor an org.
	if _, err := store.ResolveOwner(ctx, "ghost"); !errors.Is(err, plans.ErrNamespaceNotFound) {
		t.Fatalf("ResolveOwner(ghost) err = %v; want ErrNamespaceNotFound", err)
	}
}

// All reads every plan row at once, with its manager.
func TestStoreAll(t *testing.T) {
	ctx := context.Background()
	store := plans.New(dbtest.Open(t))
	if err := store.Set(ctx, "alice", plans.TierPro); err != nil {
		t.Fatal(err)
	}
	if err := store.SetManaged(ctx, "acme", plans.TierMax, plans.ManagedStripe); err != nil {
		t.Fatal(err)
	}
	got, err := store.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]plans.Plan{
		"alice": {Tier: plans.TierPro, ManagedBy: plans.ManagedManual},
		"acme":  {Tier: plans.TierMax, ManagedBy: plans.ManagedStripe},
	}
	if len(got) != len(want) || got["alice"] != want["alice"] || got["acme"] != want["acme"] {
		t.Fatalf("All = %v; want %v", got, want)
	}
}
