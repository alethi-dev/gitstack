package registry

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// The race tests below start the writes that a single SQLite writer keeps
// apart. They pass on SQLite; on Postgres they are what proves the
// transactions hold (docs/design/2026-10-30-app-tables-to-postgres.md, Code
// that assumes one writer).

const raceRounds = 20

// Two owners demoting each other at once leave the org with one owner,
// never none: the owner count in each guard sees the other's demotion.
func TestSetRoleGuardedConcurrentDemotionsKeepAnOwner(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	oms, ons := NewOrgMemberSQLiteStoreRW(read, write), NewOrgNamespaceSQLiteStoreRW(read, write)
	mustAddOrg(t, ons, "acme")
	for i := range raceRounds {
		for _, u := range []string{"alice", "bob"} {
			if err := oms.SeedOwner(ctx, "acme", u, "2026-11-01T00:00:00Z"); err != nil {
				t.Fatal(err)
			}
		}
		var errs [2]error
		dbtest.Together(
			func() { _, errs[0] = oms.SetRoleGuarded(ctx, "acme", "bob", OrgRoleMember, true) },
			func() { _, errs[1] = oms.SetRoleGuarded(ctx, "acme", "alice", OrgRoleMember, true) },
		)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: SetRoleGuarded: %v", i, err)
			}
		}
		if n, err := oms.CountOwners(ctx, "acme"); err != nil || n != 1 {
			t.Fatalf("round %d: owners = %d, %v; want 1", i, n, err)
		}
	}
}

// The same for two owners removing each other.
func TestRemoveGuardedConcurrentRemovalsKeepAnOwner(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	oms, ons := NewOrgMemberSQLiteStoreRW(read, write), NewOrgNamespaceSQLiteStoreRW(read, write)
	mustAddOrg(t, ons, "acme")
	for i := range raceRounds {
		for _, u := range []string{"alice", "bob"} {
			if _, err := oms.Insert(ctx, OrgMember{OrgHandle: "acme", UserULID: u, Role: OrgRoleOwner, CreatedAt: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		var removed [2]bool
		var errs [2]error
		dbtest.Together(
			func() { removed[0], errs[0] = oms.RemoveGuarded(ctx, "acme", "bob", true) },
			func() { removed[1], errs[1] = oms.RemoveGuarded(ctx, "acme", "alice", true) },
		)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: RemoveGuarded: %v", i, err)
			}
		}
		if removed[0] == removed[1] {
			t.Fatalf("round %d: removed = %v; want exactly one removal", i, removed)
		}
		if n, err := oms.CountOwners(ctx, "acme"); err != nil || n != 1 {
			t.Fatalf("round %d: owners = %d, %v; want 1", i, n, err)
		}
		for _, u := range []string{"alice", "bob"} {
			if err := oms.Remove(ctx, "acme", u); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A removal racing the automatic sync's upsert never ends with the removed
// user back in the org: either the sync ran first and the removal deleted
// its row, or the removal ran first and the sync saw its record.
func TestRemoveGuardedRacingSyncDoesNotReadd(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	oms, ons := NewOrgMemberSQLiteStoreRW(read, write), NewOrgNamespaceSQLiteStoreRW(read, write)
	mustAddOrg(t, ons, "acme")
	if err := oms.SeedOwner(ctx, "acme", "owner", "t"); err != nil {
		t.Fatal(err)
	}
	for i := range raceRounds {
		if _, err := oms.Insert(ctx, OrgMember{OrgHandle: "acme", UserULID: "carol", Role: OrgRoleMember, CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
		var errs [2]error
		dbtest.Together(
			func() { _, errs[0] = oms.RemoveGuarded(ctx, "acme", "carol", true) },
			func() {
				errs[1] = oms.Upsert(ctx, OrgMember{OrgHandle: "acme", UserULID: "carol", Role: OrgRoleMember, CreatedAt: "t"})
			},
		)
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", i, err)
			}
		}
		if _, ok := oms.Get(ctx, "acme", "carol"); ok {
			t.Fatalf("round %d: the sync brought a removed member back", i)
		}
	}
}
