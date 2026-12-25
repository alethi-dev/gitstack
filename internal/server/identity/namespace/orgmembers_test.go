package namespace

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// memberStore returns a fresh database-backed OrgMemberStore seeded with the
// "acme" org and its owner. The migrations enforce the role CHECK and the
// org_namespaces FK, so exercising the real store keeps the guard tests
// honest.
func memberStore(t *testing.T) registry.OrgMemberStore {
	t.Helper()
	sqlDB := dbtest.Open(t)
	if err := registry.NewOrgNamespacePostgresStore(sqlDB).Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: "owner1", CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	oms := registry.NewOrgMemberPostgresStore(sqlDB)
	if err := oms.SeedOwner(context.Background(), "acme", "owner1", "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	return oms
}

func mustRole(t *testing.T, oms registry.OrgMemberStore, user, want string) {
	t.Helper()
	m, ok := oms.Get(context.Background(), "acme", user)
	if !ok {
		t.Fatalf("member %s missing", user)
	}
	if m.Role != want {
		t.Fatalf("member %s role = %q; want %q", user, m.Role, want)
	}
}

func TestAddOrgMember(t *testing.T) {
	oms := memberStore(t)

	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2", registry.OrgRoleMember); err != nil {
		t.Fatalf("admin adds member: %v", err)
	}
	mustRole(t, oms, "u2", registry.OrgRoleMember)

	// Adding an existing member must fail loudly, not silently keep the row.
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleAdmin); !errors.Is(err, ErrAlreadyOrgMember) {
		t.Fatalf("re-add = %v; want ErrAlreadyOrgMember", err)
	}
	mustRole(t, oms, "u2", registry.OrgRoleMember)

	// Only owners add owners.
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u3", registry.OrgRoleOwner); !errors.Is(err, ErrOwnerRoleRequired) {
		t.Fatalf("admin adds owner = %v; want ErrOwnerRoleRequired", err)
	}
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u3", registry.OrgRoleOwner); err != nil {
		t.Fatalf("owner adds owner: %v", err)
	}

	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u4", "supervisor"); !errors.Is(err, ErrInvalidOrgRole) {
		t.Fatalf("bad role = %v; want ErrInvalidOrgRole", err)
	}
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleMember, "acme", "u4", registry.OrgRoleMember); !errors.Is(err, ErrNotOrgManager) {
		t.Fatalf("member actor = %v; want ErrNotOrgManager", err)
	}
}

func TestSetOrgMemberRole(t *testing.T) {
	oms := memberStore(t)
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}

	// Admin actors move members between member and admin.
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2", registry.OrgRoleAdmin); err != nil {
		t.Fatalf("admin promotes to admin: %v", err)
	}
	mustRole(t, oms, "u2", registry.OrgRoleAdmin)

	// Only owners grant the owner role.
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2", registry.OrgRoleOwner); !errors.Is(err, ErrOwnerRoleRequired) {
		t.Fatalf("admin grants owner = %v; want ErrOwnerRoleRequired", err)
	}
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleOwner); err != nil {
		t.Fatalf("owner grants owner: %v", err)
	}

	// Only owners demote an owner — and demoting is fine while another
	// owner remains.
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2", registry.OrgRoleMember); !errors.Is(err, ErrOwnerRoleRequired) {
		t.Fatalf("admin demotes owner = %v; want ErrOwnerRoleRequired", err)
	}
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleMember); err != nil {
		t.Fatalf("owner demotes co-owner: %v", err)
	}
	mustRole(t, oms, "u2", registry.OrgRoleMember)

	// The final owner can never be demoted.
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleOwner, "acme", "owner1", registry.OrgRoleAdmin); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("demote last owner = %v; want ErrLastOwner", err)
	}
	mustRole(t, oms, "owner1", registry.OrgRoleOwner)

	// Re-asserting the current role is a no-op success, even for the last
	// owner (no demotion happens).
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleOwner, "acme", "owner1", registry.OrgRoleOwner); err != nil {
		t.Fatalf("same-role set: %v", err)
	}

	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleOwner, "acme", "ghost", registry.OrgRoleMember); !errors.Is(err, registry.ErrOrgMemberNotFound) {
		t.Fatalf("missing member = %v; want ErrOrgMemberNotFound", err)
	}
}

func TestRemoveOrgMember(t *testing.T) {
	oms := memberStore(t)
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}

	// Admin actors remove members.
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "u2"); err != nil {
		t.Fatalf("admin removes member: %v", err)
	}
	if _, ok := oms.Get(context.Background(), "acme", "u2"); ok {
		t.Fatal("member still present after remove")
	}

	// Only owners remove owners; the final owner can never be removed.
	if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "owner2", registry.OrgRoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleAdmin, "acme", "owner2"); !errors.Is(err, ErrOwnerRoleRequired) {
		t.Fatalf("admin removes owner = %v; want ErrOwnerRoleRequired", err)
	}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "owner2"); err != nil {
		t.Fatalf("owner removes co-owner: %v", err)
	}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "owner1"); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("remove last owner = %v; want ErrLastOwner", err)
	}
	mustRole(t, oms, "owner1", registry.OrgRoleOwner)

	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "ghost"); !errors.Is(err, registry.ErrOrgMemberNotFound) {
		t.Fatalf("missing member = %v; want ErrOrgMemberNotFound", err)
	}
}

// raceMemberStore simulates writes racing the ops' pre-read: Get returns the
// queued rows in order (nil means absent) and the guarded writes report a
// canned result while recording the actorIsOwner flag they were handed. The
// embedded nil interface panics on any other method, keeping the fake honest.
type raceMemberStore struct {
	registry.OrgMemberStore
	gets         []*registry.OrgMember
	changed      bool
	actorIsOwner []bool
}

func (f *raceMemberStore) Get(ctx context.Context, orgHandle, userULID string) (*registry.OrgMember, bool) {
	if len(f.gets) == 0 {
		return nil, false
	}
	m := f.gets[0]
	f.gets = f.gets[1:]
	return m, m != nil
}

func (f *raceMemberStore) SetRoleGuarded(ctx context.Context, orgHandle, userULID, role string, actorIsOwner bool) (bool, error) {
	f.actorIsOwner = append(f.actorIsOwner, actorIsOwner)
	return f.changed, nil
}

func (f *raceMemberStore) RemoveGuarded(ctx context.Context, orgHandle, userULID string, actorIsOwner bool) (bool, error) {
	f.actorIsOwner = append(f.actorIsOwner, actorIsOwner)
	return f.changed, nil
}

// TestOrgMemberOps_ConcurrentPromotion drives the check-then-act race end to
// end: the pre-read sees a plain member, the target is promoted to owner
// before the guarded write, and the write reports no change. An admin actor
// must surface ErrOwnerRoleRequired (the statement refused a non-owner actor);
// an owner actor must surface ErrLastOwner (the statement refused the final
// owner). Neither may misreport the other's error or claim success.
func TestOrgMemberOps_ConcurrentPromotion(t *testing.T) {
	member := &registry.OrgMember{OrgHandle: "acme", UserULID: "u2", Role: registry.OrgRoleMember}
	owner := &registry.OrgMember{OrgHandle: "acme", UserULID: "u2", Role: registry.OrgRoleOwner}

	type op func(oms registry.OrgMemberStore, actorRole string) error
	ops := map[string]op{
		"set": func(oms registry.OrgMemberStore, actorRole string) error {
			// The target role must differ from the pre-read row's role (member)
			// or the op no-ops before the write; admin-to-admin passes the
			// pre-checks for both actor roles.
			return SetOrgMemberRole(context.Background(), oms, actorRole, "acme", "u2", registry.OrgRoleAdmin)
		},
		"remove": func(oms registry.OrgMemberStore, actorRole string) error {
			return RemoveOrgMember(context.Background(), oms, actorRole, "acme", "u2")
		},
	}
	for name, run := range ops {
		t.Run(name, func(t *testing.T) {
			// Admin actor: the guarded write must be told the actor is not an
			// owner, and the blocked write reads as an authority error.
			oms := &raceMemberStore{gets: []*registry.OrgMember{member, owner}}
			if err := run(oms, registry.OrgRoleAdmin); !errors.Is(err, ErrOwnerRoleRequired) {
				t.Fatalf("admin racing promotion = %v; want ErrOwnerRoleRequired", err)
			}
			if len(oms.actorIsOwner) != 1 || oms.actorIsOwner[0] {
				t.Fatalf("guarded write actorIsOwner calls = %v; want one false", oms.actorIsOwner)
			}

			// Owner actor: the same blocked write reads as the last-owner guard.
			oms = &raceMemberStore{gets: []*registry.OrgMember{member, owner}}
			if err := run(oms, registry.OrgRoleOwner); !errors.Is(err, ErrLastOwner) {
				t.Fatalf("owner racing promotion = %v; want ErrLastOwner", err)
			}
			if len(oms.actorIsOwner) != 1 || !oms.actorIsOwner[0] {
				t.Fatalf("guarded write actorIsOwner calls = %v; want one true", oms.actorIsOwner)
			}
		})
	}
}

// TestOrgMemberOps_ConcurrentModification covers the delete+reinsert race: the
// guarded write changed nothing, yet the re-read finds a NON-owner row. No
// guard can block a non-owner row, so the row must have been replaced
// mid-flight — the ops must report a retryable conflict, not ErrLastOwner and
// not not-found.
func TestOrgMemberOps_ConcurrentModification(t *testing.T) {
	member := &registry.OrgMember{OrgHandle: "acme", UserULID: "u2", Role: registry.OrgRoleMember}

	oms := &raceMemberStore{gets: []*registry.OrgMember{member, member}}
	if err := SetOrgMemberRole(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2", registry.OrgRoleAdmin); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("set over replaced row = %v; want ErrConcurrentModification", err)
	}

	oms = &raceMemberStore{gets: []*registry.OrgMember{member, member}}
	if err := RemoveOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", "u2"); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("remove over replaced row = %v; want ErrConcurrentModification", err)
	}
}

func TestLeaveOrg(t *testing.T) {
	oms := memberStore(t)
	for _, u := range []struct{ ulid, role string }{
		{"member1", registry.OrgRoleMember},
		{"admin1", registry.OrgRoleAdmin},
		{"owner2", registry.OrgRoleOwner},
	} {
		if err := AddOrgMember(context.Background(), oms, registry.OrgRoleOwner, "acme", u.ulid, u.role); err != nil {
			t.Fatal(err)
		}
	}

	// Members and admins leave on their own say.
	for _, u := range []string{"member1", "admin1"} {
		if err := LeaveOrg(context.Background(), oms, "acme", u); err != nil {
			t.Fatalf("%s leaves: %v", u, err)
		}
		if _, ok := oms.Get(context.Background(), "acme", u); ok {
			t.Fatalf("%s still a member after leaving", u)
		}
	}

	// An owner leaves while another owner remains; the last one can't.
	if err := LeaveOrg(context.Background(), oms, "acme", "owner2"); err != nil {
		t.Fatalf("co-owner leaves: %v", err)
	}
	if err := LeaveOrg(context.Background(), oms, "acme", "owner1"); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("last owner leaves = %v; want ErrLastOwner", err)
	}
	mustRole(t, oms, "owner1", registry.OrgRoleOwner)

	if err := LeaveOrg(context.Background(), oms, "acme", "ghost"); !errors.Is(err, registry.ErrOrgMemberNotFound) {
		t.Fatalf("non-member leaves = %v; want ErrOrgMemberNotFound", err)
	}
}

// TestLeaveOrg_PromotedMidFlight: a member promoted to owner between the
// read and the guarded write is refused as a non-owner actor; that is a
// race to retry, not a last-owner refusal.
func TestLeaveOrg_PromotedMidFlight(t *testing.T) {
	member := &registry.OrgMember{OrgHandle: "acme", UserULID: "u2", Role: registry.OrgRoleMember}
	owner := &registry.OrgMember{OrgHandle: "acme", UserULID: "u2", Role: registry.OrgRoleOwner}
	oms := &raceMemberStore{gets: []*registry.OrgMember{member, owner}}
	if err := LeaveOrg(context.Background(), oms, "acme", "u2"); !errors.Is(err, ErrConcurrentModification) {
		t.Fatalf("leave after promotion = %v; want ErrConcurrentModification", err)
	}
	if len(oms.actorIsOwner) != 1 || oms.actorIsOwner[0] {
		t.Fatalf("guarded write actorIsOwner = %v; want [false]", oms.actorIsOwner)
	}
}
