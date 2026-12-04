package namespace

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// syncStores returns real SQLite org stores holding the "acme" org, linked
// to GitHub App installation 42, with owner1 as its owner.
func syncStores(t *testing.T) (registry.OrgNamespaceStore, registry.OrgMemberStore) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	ons := registry.NewOrgNamespaceSQLiteStore(sqlDB)
	if err := ons.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 42,
		CreatedByULID: "owner1", CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	oms := registry.NewOrgMemberSQLiteStore(sqlDB)
	if err := oms.SeedOwner(context.Background(), "acme", "owner1", "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	return ons, oms
}

func isMember(oms registry.OrgMemberStore, user string) bool {
	_, ok := oms.Get(context.Background(), "acme", user)
	return ok
}

// A member an admin removed keeps the org's installation on GitHub, so every
// later sync sees it again. The removal must stick until an explicit add.
func TestRemoveOrgMember_SticksAgainstSync(t *testing.T) {
	ons, oms := syncStores(t)

	if err := SyncOrgMemberships(context.Background(), ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if !isMember(oms, "u2") {
		t.Fatal("sync did not add u2")
	}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := SyncOrgMemberships(context.Background(), ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if isMember(oms, "u2") {
		t.Fatal("sync re-added a removed member")
	}

	// An explicit add lifts the removal, and sync maintains the row again.
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2", registry.OrgRoleMember); err != nil {
		t.Fatalf("explicit re-add: %v", err)
	}
	if !isMember(oms, "u2") {
		t.Fatal("explicit add did not restore u2")
	}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2"); err != nil {
		t.Fatal(err)
	}
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2", registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	if err := SyncOrgMemberships(context.Background(), ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	mustRole(t, oms, "u2", registry.OrgRoleMember)
}

// A removal is per user: other users with the same installation still sync
// in, and a refused removal (the last owner) records nothing.
func TestRemoveOrgMember_RemovalIsScoped(t *testing.T) {
	ons, oms := syncStores(t)

	if err := SyncOrgMemberships(context.Background(), ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2"); err != nil {
		t.Fatal(err)
	}
	if err := SyncOrgMemberships(context.Background(), ons, oms, "u3", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if !isMember(oms, "u3") {
		t.Fatal("another user's removal blocked u3")
	}

	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "owner1"); err == nil {
		t.Fatal("removing the last owner succeeded")
	}
	// owner1 is still a member; a refused removal must not have recorded
	// anything that would later keep them out.
	if err := oms.Remove(context.Background(), "acme", "owner1"); err != nil {
		t.Fatal(err)
	}
	if err := SyncOrgMemberships(context.Background(), ons, oms, "owner1", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if !isMember(oms, "owner1") {
		t.Fatal("a refused removal left a record that blocks sync")
	}
}

// Automatic sync never takes an org past its plan's member cap: a new member
// is skipped while the org is at the cap and joins on a later sync once a
// seat frees. Existing members are not affected by the cap.
func TestSyncOrgMemberships_RespectsMemberCap(t *testing.T) {
	ons, oms := syncStores(t)
	const maxMembers = 2
	atSeatLimit := func(org string) bool {
		n, err := oms.CountByOrg(context.Background(), org)
		return err != nil || n >= maxMembers
	}

	if err := SyncOrgMemberships(context.Background(), ons, oms, "u2", []int64{42}, atSeatLimit); err != nil {
		t.Fatal(err)
	}
	if !isMember(oms, "u2") {
		t.Fatal("u2 should fill the second seat")
	}
	if err := SyncOrgMemberships(context.Background(), ons, oms, "u3", []int64{42}, atSeatLimit); err != nil {
		t.Fatal(err)
	}
	if isMember(oms, "u3") {
		t.Fatal("sync added u3 past the member cap")
	}
	if n, _ := oms.CountByOrg(context.Background(), "acme"); n != maxMembers {
		t.Fatalf("acme has %d members; want %d", n, maxMembers)
	}
	// A re-sync of an existing member at the cap is a no-op, not a refusal.
	if err := SyncOrgMemberships(context.Background(), ons, oms, "u2", []int64{42}, atSeatLimit); err != nil {
		t.Fatal(err)
	}
	mustRole(t, oms, "u2", registry.OrgRoleMember)

	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2"); err != nil {
		t.Fatal(err)
	}
	if err := SyncOrgMemberships(context.Background(), ons, oms, "u3", []int64{42}, atSeatLimit); err != nil {
		t.Fatal(err)
	}
	if !isMember(oms, "u3") {
		t.Fatal("u3 should join once a seat frees")
	}
}
