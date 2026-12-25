package registry

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// newOrgMemberTestStore returns a member store plus an org namespace store on
// the same DB. org_members.org_handle has a foreign key onto org_namespaces,
// so tests must create the org row before inserting members.
func newOrgMemberTestStore(t *testing.T) (*OrgMemberPostgresStore, *OrgNamespacePostgresStore) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	return NewOrgMemberPostgresStore(sqlDB), NewOrgNamespacePostgresStore(sqlDB)
}

func mustAddOrg(t *testing.T, ons *OrgNamespacePostgresStore, handle string) {
	t.Helper()
	if err := ons.Add(context.Background(), OrgNamespace{Handle: handle, GitHubOwner: handle, CreatedByULID: "creator"}); err != nil {
		t.Fatalf("add org %q: %v", handle, err)
	}
}

func TestOrgMemberStore_UpsertAndGet(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	in := OrgMember{
		OrgHandle: "acme", UserULID: "alice",
		Role: OrgRoleOwner, CreatedAt: "2026-07-10T00:00:00Z",
	}
	if err := oms.Upsert(context.Background(), in); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, ok := oms.Get(context.Background(), "acme", "alice")
	if !ok {
		t.Fatal("Get did not find the member")
	}
	if got.Role != OrgRoleOwner || got.CreatedAt != "2026-07-10T00:00:00Z" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestOrgMemberStore_UpsertIsInsertOrIgnore(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleOwner}); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	// A later additive-sync upsert as plain member must NOT downgrade the
	// existing owner row.
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleMember}); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	got, ok := oms.Get(context.Background(), "acme", "alice")
	if !ok {
		t.Fatal("member missing after second upsert")
	}
	if got.Role != OrgRoleOwner {
		t.Fatalf("upsert downgraded role: got %q, want %q", got.Role, OrgRoleOwner)
	}
	if n, err := oms.CountByOrg(context.Background(), "acme"); err != nil || n != 1 {
		t.Fatalf("CountByOrg = %d, %v; want 1, nil", n, err)
	}
}

func TestOrgMemberStore_UpsertRejectsInvalidRole(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: "sudo"}); err == nil {
		t.Fatal("upsert with an invalid role should fail the CHECK constraint")
	}
}

func TestOrgMemberStore_SetRoleGuardedPersists(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	changed, err := oms.SetRoleGuarded(context.Background(), "acme", "alice", OrgRoleAdmin, false)
	if err != nil || !changed {
		t.Fatalf("set role: changed=%v err=%v", changed, err)
	}
	got, _ := oms.Get(context.Background(), "acme", "alice")
	if got.Role != OrgRoleAdmin {
		t.Fatalf("role after SetRoleGuarded: got %q, want %q", got.Role, OrgRoleAdmin)
	}
}

func TestOrgMemberStore_SeedOwner(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	// Inserts when absent.
	if err := oms.SeedOwner(context.Background(), "acme", "alice", "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	got, _ := oms.Get(context.Background(), "acme", "alice")
	if got == nil || got.Role != OrgRoleOwner {
		t.Fatalf("seeded role: got %+v, want owner", got)
	}
	// Promotes when a concurrent member sync won the insert.
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "bob", Role: OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if err := oms.SeedOwner(context.Background(), "acme", "bob", "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("seed owner over member: %v", err)
	}
	got, _ = oms.Get(context.Background(), "acme", "bob")
	if got == nil || got.Role != OrgRoleOwner {
		t.Fatalf("promoted role: got %+v, want owner", got)
	}
}

// TestOrgMemberStore_GuardedWrites proves the guards are atomic at the
// statement level: an owner row only changes or disappears for an owner actor
// and while another owner remains, regardless of what any advisory pre-check
// observed.
func TestOrgMemberStore_GuardedWrites(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	for _, u := range []string{"alice", "bob"} {
		if err := oms.SeedOwner(context.Background(), "acme", u, "2026-07-10T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	// A non-owner actor never touches an owner row, even with two owners.
	// This is the concurrent-promotion race: an admin's pre-read saw a plain
	// member, the target became owner before the write, and the statement
	// itself must refuse.
	changed, err := oms.SetRoleGuarded(context.Background(), "acme", "alice", OrgRoleMember, false)
	if err != nil || changed {
		t.Fatalf("non-owner actor demotes owner: changed=%v err=%v; want unchanged", changed, err)
	}
	removed, err := oms.RemoveGuarded(context.Background(), "acme", "alice", false)
	if err != nil || removed {
		t.Fatalf("non-owner actor removes owner: removed=%v err=%v; want blocked", removed, err)
	}
	// Two owners, owner actor: demoting one succeeds.
	changed, err = oms.SetRoleGuarded(context.Background(), "acme", "alice", OrgRoleMember, true)
	if err != nil || !changed {
		t.Fatalf("demote with two owners: changed=%v err=%v", changed, err)
	}
	// One owner left: demoting is refused by the statement itself, even for
	// an owner actor.
	changed, err = oms.SetRoleGuarded(context.Background(), "acme", "bob", OrgRoleMember, true)
	if err != nil || changed {
		t.Fatalf("demote last owner: changed=%v err=%v; want unchanged", changed, err)
	}
	// So is removal.
	removed, err = oms.RemoveGuarded(context.Background(), "acme", "bob", true)
	if err != nil || removed {
		t.Fatalf("remove last owner: removed=%v err=%v; want blocked", removed, err)
	}
	// Non-owner rows are unaffected by either guard, whoever the actor is.
	removed, err = oms.RemoveGuarded(context.Background(), "acme", "alice", false)
	if err != nil || !removed {
		t.Fatalf("remove member: removed=%v err=%v", removed, err)
	}
	// Missing member reports no change.
	if changed, _ := oms.SetRoleGuarded(context.Background(), "acme", "ghost", OrgRoleAdmin, true); changed {
		t.Fatal("guarded set on missing member must report no change")
	}
}

func TestOrgMemberStore_InsertReportsConflict(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	inserted, err := oms.Insert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleMember})
	if err != nil || !inserted {
		t.Fatalf("first insert: inserted=%v err=%v", inserted, err)
	}
	inserted, err = oms.Insert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleAdmin})
	if err != nil || inserted {
		t.Fatalf("conflicting insert: inserted=%v err=%v; want false", inserted, err)
	}
	if got, _ := oms.Get(context.Background(), "acme", "alice"); got.Role != OrgRoleMember {
		t.Fatalf("conflicting insert must not change role: %+v", got)
	}
}

func TestOrgMemberStore_Remove(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if err := oms.Remove(context.Background(), "acme", "alice"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := oms.Get(context.Background(), "acme", "alice"); ok {
		t.Fatal("member should be gone after Remove")
	}
}

// Removing someone hands the org repos they are the recorded owner of to the
// org's longest-standing owner, on both removal paths. Their repos in other
// namespaces, and other people's org repos, stay as they were.
func TestOrgMemberStore_RemoveHandsOffOrgRepos(t *testing.T) {
	for _, guarded := range []bool{true, false} {
		sqlDB := dbtest.Open(t)
		oms, ons, repos := NewOrgMemberPostgresStore(sqlDB), NewOrgNamespacePostgresStore(sqlDB), NewPostgresStore(sqlDB)
		mustAddOrg(t, ons, "acme")
		for _, m := range []OrgMember{
			{OrgHandle: "acme", UserULID: "olivia", Role: OrgRoleOwner, CreatedAt: "2026-01-01T00:00:00Z"},
			{OrgHandle: "acme", UserULID: "oscar", Role: OrgRoleOwner, CreatedAt: "2026-02-01T00:00:00Z"},
			{OrgHandle: "acme", UserULID: "sam", Role: OrgRoleMember, CreatedAt: "2026-03-01T00:00:00Z"},
		} {
			if err := oms.Upsert(context.Background(), m); err != nil {
				t.Fatal(err)
			}
		}
		for _, r := range []Repo{
			{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api", OwnerULID: "sam"},
			{ID: repotest.ID("acme", "web"), Namespace: "acme", Name: "web", OwnerULID: "oscar"},
			{ID: repotest.ID("sam", "dotfiles"), Namespace: "sam", Name: "dotfiles", OwnerULID: "sam"},
		} {
			if err := repos.Create(context.Background(), r); err != nil {
				t.Fatal(err)
			}
		}
		if guarded {
			if ok, err := oms.RemoveGuarded(context.Background(), "acme", "sam", false); err != nil || !ok {
				t.Fatalf("RemoveGuarded = %v, %v", ok, err)
			}
		} else if err := oms.Remove(context.Background(), "acme", "sam"); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"acme/api": "olivia", "acme/web": "oscar", "sam/dotfiles": "sam"} {
			ns, repo, _ := strings.Cut(name, "/")
			got, ok := repos.Get(context.Background(), ns, repo)
			if !ok || got.OwnerULID != want {
				t.Fatalf("guarded=%v: %s owner = %+v, want %q", guarded, name, got, want)
			}
		}
	}
}

// An org left with no owner has no one to hand repos to, so they keep their
// recorded owner rather than losing it.
func TestOrgMemberStore_RemoveKeepsOwnerWithNoOneToHandTo(t *testing.T) {
	sqlDB := dbtest.Open(t)
	oms, ons, repos := NewOrgMemberPostgresStore(sqlDB), NewOrgNamespacePostgresStore(sqlDB), NewPostgresStore(sqlDB)
	mustAddOrg(t, ons, "acme")
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "sam", Role: OrgRoleOwner}); err != nil {
		t.Fatal(err)
	}
	if err := repos.Create(context.Background(), Repo{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api", OwnerULID: "sam"}); err != nil {
		t.Fatal(err)
	}
	if err := oms.Remove(context.Background(), "acme", "sam"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repos.Get(context.Background(), "acme", "api"); got == nil || got.OwnerULID != "sam" {
		t.Fatalf("owner = %+v, want sam kept", got)
	}
}

func TestOrgMemberStore_GetMissing(t *testing.T) {
	oms, _ := newOrgMemberTestStore(t)
	if _, ok := oms.Get(context.Background(), "acme", "nope"); ok {
		t.Fatal("Get should report not-found for an unknown member")
	}
}

func TestOrgMemberStore_ListByOrgAndHandlesFor(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	mustAddOrg(t, ons, "beta")
	for _, m := range []OrgMember{
		{OrgHandle: "acme", UserULID: "bob", Role: OrgRoleMember},
		{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleOwner},
		{OrgHandle: "beta", UserULID: "alice", Role: OrgRoleMember},
	} {
		if err := oms.Upsert(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	members := oms.ListByOrg(context.Background(), "acme")
	if len(members) != 2 || members[0].UserULID != "alice" || members[1].UserULID != "bob" {
		t.Fatalf("ListByOrg should return acme members ordered by user, got %+v", members)
	}
	handles := oms.OrgHandlesFor(context.Background(), "alice")
	if len(handles) != 2 || handles[0] != "acme" || handles[1] != "beta" {
		t.Fatalf("OrgHandlesFor should return both orgs ordered by handle, got %v", handles)
	}
	roles := oms.MembershipsFor(context.Background(), "alice")
	if len(roles) != 2 || roles["acme"] != OrgRoleOwner || roles["beta"] != OrgRoleMember {
		t.Fatalf("MembershipsFor should map each org to alice's role, got %v", roles)
	}
	if roles := oms.MembershipsFor(context.Background(), "nobody"); roles != nil {
		t.Fatalf("MembershipsFor for a user with no orgs should be nil, got %v", roles)
	}
	if n, err := oms.CountByOrg(context.Background(), "acme"); err != nil || n != 2 {
		t.Fatalf("CountByOrg(acme) = %d, %v; want 2, nil", n, err)
	}
	if n, err := oms.CountByOrg(context.Background(), "beta"); err != nil || n != 1 {
		t.Fatalf("CountByOrg(beta) = %d, %v; want 1, nil", n, err)
	}
}

// TestOrgMemberStore_CountByOrgSurfacesReadErrors is the reason CountByOrg
// returns an error: a swallowed-to-0 read failure is billing-authoritative
// input for seat sync and must not be mistaken for a genuinely empty
// org. Same injection recipe as registry's
// TestListByNamespaceSurfacesReadErrors: close the DB out from under
// the store.
func TestOrgMemberStore_CountByOrgSurfacesReadErrors(t *testing.T) {
	sqlDB := dbtest.Open(t)
	oms := NewOrgMemberPostgresStore(sqlDB)
	ons := NewOrgNamespacePostgresStore(sqlDB)
	mustAddOrg(t, ons, "acme")
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := oms.CountByOrg(context.Background(), "acme"); err == nil {
		t.Fatalf("CountByOrg on a failed DB returned nil error (n=%d); billing callers would treat this as a real empty org", n)
	}
}

func TestOrgMemberStore_CountOwners(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if got, err := oms.CountOwners(context.Background(), "acme"); err != nil || got != 0 {
		t.Fatalf("empty org: got %d, %v; want 0, nil", got, err)
	}
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if got, err := oms.CountOwners(context.Background(), "acme"); err != nil || got != 0 {
		t.Fatalf("member-only org: got %d, %v; want 0, nil", got, err)
	}
	if err := oms.SeedOwner(context.Background(), "acme", "bob", "2026-07-10T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	// Handle is lowercased like the sibling reads.
	if got, err := oms.CountOwners(context.Background(), "ACME"); err != nil || got != 1 {
		t.Fatalf("owned org: got %d, %v; want 1, nil", got, err)
	}
}

func TestOrgMemberStore_HandleIsCaseInsensitive(t *testing.T) {
	oms, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if err := oms.Upsert(context.Background(), OrgMember{OrgHandle: "ACME", UserULID: "alice", Role: OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if _, ok := oms.Get(context.Background(), "Acme", "alice"); !ok {
		t.Fatal("handles should be lowercased on both write and read")
	}
}
