package namespace

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func mustSource(t *testing.T, oms registry.OrgMemberStore, user, want string) {
	t.Helper()
	m, ok := oms.Get(context.Background(), "acme", user)
	if !ok {
		t.Fatalf("member %s missing", user)
	}
	if m.Source != want {
		t.Fatalf("member %s source = %q; want %q", user, m.Source, want)
	}
}

// Rows the GitHub sync inserts are GitHub's; rows an owner or admin adds,
// and the org's seeded owner, are GitStack's own.
func TestOrgMemberSource(t *testing.T) {
	ons, oms := syncStores(t)
	ctx := context.Background()

	mustSource(t, oms, "owner1", registry.OrgMemberSourceManual)
	if err := SyncOrgMemberships(ctx, ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	mustSource(t, oms, "u2", registry.OrgMemberSourceGitHub)
	if err := AddOrgMember(ctx, oms, registry.OrgRoleOwner, "acme", "u3", registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	mustSource(t, oms, "u3", registry.OrgMemberSourceManual)

	// An owner changing a GitHub member's role takes the row over.
	if err := SetOrgMemberRole(ctx, oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleAdmin); err != nil {
		t.Fatal(err)
	}
	mustSource(t, oms, "u2", registry.OrgMemberSourceManual)
}

// GitHub removes the members it added, once and without a trace that would
// keep them out: an admin of the GitHub org again joins again.
func TestRemoveGitHubOrgMember_RemovesGitHubRows(t *testing.T) {
	ons, oms := syncStores(t)
	ctx := context.Background()
	if err := SyncOrgMemberships(ctx, ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}

	removed, err := RemoveGitHubOrgMember(ctx, oms, "acme", "u2")
	if err != nil || !removed {
		t.Fatalf("remove: removed=%v err=%v; want true, nil", removed, err)
	}
	if isMember(oms, "u2") {
		t.Fatal("u2 is still a member")
	}
	removed, err = RemoveGitHubOrgMember(ctx, oms, "acme", "u2")
	if err != nil || removed {
		t.Fatalf("second remove: removed=%v err=%v; want false, nil", removed, err)
	}
	if err := SyncOrgMemberships(ctx, ons, oms, "u2", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if !isMember(oms, "u2") {
		t.Fatal("a GitHub removal kept u2 out of a later sync")
	}
}

// GitHub never removes a member GitStack's own people added or chose to keep,
// nor an owner.
func TestRemoveGitHubOrgMember_KeepsManualRows(t *testing.T) {
	ons, oms := syncStores(t)
	ctx := context.Background()
	if err := AddOrgMember(ctx, oms, registry.OrgRoleOwner, "acme", "manual", registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	if err := SyncOrgMemberships(ctx, ons, oms, "promoted", []int64{42}, nil); err != nil {
		t.Fatal(err)
	}
	if err := SetOrgMemberRole(ctx, oms, registry.OrgRoleOwner, "acme", "promoted", registry.OrgRoleAdmin); err != nil {
		t.Fatal(err)
	}

	for _, u := range []string{"manual", "promoted", "owner1"} {
		removed, err := RemoveGitHubOrgMember(ctx, oms, "acme", u)
		if err != nil || removed {
			t.Fatalf("remove %s: removed=%v err=%v; want false, nil", u, removed, err)
		}
		if !isMember(oms, u) {
			t.Fatalf("GitHub removed %s", u)
		}
	}
}

// The GitHub members are what a sweep re-checks: never a manual row, never
// an owner.
func TestGitHubSourcedMembers(t *testing.T) {
	ons, oms := syncStores(t)
	ctx := context.Background()
	for _, u := range []string{"u2", "u3"} {
		if err := SyncOrgMemberships(ctx, ons, oms, u, []int64{42}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := AddOrgMember(ctx, oms, registry.OrgRoleOwner, "acme", "manual", registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}

	all, err := oms.GitHubSourced(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].UserULID != "u2" || all[1].UserULID != "u3" {
		t.Fatalf("GitHubSourced(all) = %+v; want u2, u3", all)
	}
	mine, err := oms.GitHubSourced(ctx, "u3")
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].UserULID != "u3" || mine[0].OrgHandle != "acme" {
		t.Fatalf("GitHubSourced(u3) = %+v; want acme/u3", mine)
	}
}
