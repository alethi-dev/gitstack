package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// TestEnsureOrgNamespace_CreatesAndIdempotent verifies that namespace.EnsureOrg
// creates the row on first call and returns the existing row on subsequent
// calls without error.
func TestEnsureOrgNamespace_CreatesAndIdempotent(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	oms := registry.NewOrgMemberPostgresStore(sqlDB)

	ns, err := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "alethi-dev", "", 0, 42, "alice")
	if err != nil {
		t.Fatalf("first call: unexpected error: %v", err)
	}
	if ns == nil {
		t.Fatal("first call: expected non-nil namespace")
	}
	if ns.InstallationID != 42 {
		t.Errorf("InstallationID: got %d, want 42", ns.InstallationID)
	}
	if ns.CreatedByULID != "alice" {
		t.Errorf("CreatedByULID: got %q, want %q", ns.CreatedByULID, "alice")
	}

	// Verify via store directly.
	stored, ok := ons.ByHandle(context.Background(), "alethi-dev")
	if !ok {
		t.Fatal("ByHandle after create: not found")
	}
	if stored.InstallationID != 42 {
		t.Errorf("stored InstallationID: got %d, want 42", stored.InstallationID)
	}

	// Creating the org must seed the creator as its owner member.
	member, memberOK := oms.Get(context.Background(), "alethi-dev", "alice")
	if !memberOK {
		t.Fatal("creator should have been seeded as an org member")
	}
	if member.Role != registry.OrgRoleOwner {
		t.Errorf("seeded member role: got %q, want %q", member.Role, registry.OrgRoleOwner)
	}

	// Second call must be idempotent.
	ns2, err2 := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "alethi-dev", "", 0, 42, "alice")
	if err2 != nil {
		t.Fatalf("second call: unexpected error: %v", err2)
	}
	if ns2 == nil {
		t.Fatal("second call: expected non-nil namespace")
	}

	// Only one row must exist.
	all := ons.All(context.Background())
	if len(all) != 1 {
		t.Errorf("expected 1 org namespace row, got %d", len(all))
	}
	if got, err := oms.CountByOrg(context.Background(), "alethi-dev"); err != nil || got != 1 {
		t.Errorf("expected 1 org member row, got %d, err %v", got, err)
	}
}

// TestEnsureOrgNamespace_HealsMissingOwner verifies the existing-org path
// re-seeds the recorded creator: an org whose owner row is missing (failed
// seed write) or was inserted as plain member (lost the race to a concurrent
// installation sync) converges back to owner on the next EnsureOrg touch.
func TestEnsureOrgNamespace_HealsMissingOwner(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	oms := registry.NewOrgMemberPostgresStore(sqlDB)

	// The heal only re-seeds creators that still exist in the users store.
	aliceULID, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: aliceULID, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("setup add creator: %v", err)
	}

	if _, err := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "acme", "", 0, 42, aliceULID); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Owner row lost entirely (e.g. the seed write failed after Add).
	if err := oms.Remove(context.Background(), "acme", aliceULID); err != nil {
		t.Fatalf("setup remove: %v", err)
	}
	if _, err := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "acme", "", 0, 42, "bob"); err != nil {
		t.Fatalf("touch: %v", err)
	}
	member, ok := oms.Get(context.Background(), "acme", aliceULID)
	if !ok || member.Role != registry.OrgRoleOwner {
		t.Fatalf("owner not healed: %+v ok=%v", member, ok)
	}
	// The toucher must not become owner — heal keys on the recorded creator.
	if m, ok := oms.Get(context.Background(), "acme", "bob"); ok && m.Role == registry.OrgRoleOwner {
		t.Fatal("second toucher must not be promoted to owner")
	}

	// Creator demoted to member by a racing sync insert (org left ownerless):
	// heal promotes back.
	if err := oms.Remove(context.Background(), "acme", aliceULID); err != nil {
		t.Fatal(err)
	}
	if err := oms.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: aliceULID, Role: registry.OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if _, err := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "acme", "", 0, 42, "carol"); err != nil {
		t.Fatal(err)
	}
	member, _ = oms.Get(context.Background(), "acme", aliceULID)
	if member == nil || member.Role != registry.OrgRoleOwner {
		t.Fatalf("creator not promoted back to owner: %+v", member)
	}

	// A creator whom the org's owners DELIBERATELY demoted stays demoted: the
	// org still has an owner, so a later touch must not re-escalate them.
	if err := oms.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: "dana", Role: registry.OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if err := oms.SeedOwner(context.Background(), "acme", "dana", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if changed, err := oms.SetRoleGuarded(context.Background(), "acme", aliceULID, registry.OrgRoleMember, true); err != nil || !changed {
		t.Fatalf("demote alice: changed=%v err=%v", changed, err)
	}
	if _, err := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "acme", "", 0, 42, aliceULID); err != nil {
		t.Fatal(err)
	}
	member, _ = oms.Get(context.Background(), "acme", aliceULID)
	if member == nil || member.Role != registry.OrgRoleMember {
		t.Fatalf("demoted creator must stay member after touch, got %+v", member)
	}
}

// TestEnsureOrgNamespace_RejectsUserHandleCollision verifies that
// namespace.EnsureOrg returns an error when the handle already belongs to a user.
func TestEnsureOrgNamespace_RejectsUserHandleCollision(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	oms := registry.NewOrgMemberPostgresStore(sqlDB)

	// Pre-add a user with handle "taken".
	uid, _ := ulid.New()
	u := users.User{
		ULID:      uid,
		Handle:    "taken",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := us.Add(context.Background(), u); err != nil {
		t.Fatalf("setup: add user: %v", err)
	}

	_, err := namespace.EnsureOrg(context.Background(), ons, oms, us, registry.NewPostgresStore(sqlDB), "taken", "", 0, 42, "creator")
	if err == nil {
		t.Fatal("expected error when handle belongs to a user, got nil")
	}

	// No org namespace should have been created.
	if _, ok := ons.ByHandle(context.Background(), "taken"); ok {
		t.Error("org namespace should NOT have been created after collision error")
	}
}

// TestSetUserInstallations pins the replace semantics: discovery is GitHub's
// current answer, so ids the user lost access to are dropped, duplicates and
// zero ids are ignored, and an empty successful answer empties the list.
func TestSetUserInstallations(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	aliceULID, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: aliceULID, Handle: "alice", GitHubInstallations: []int64{9}}); err != nil {
		t.Fatal(err)
	}
	s := &Server{users: us}

	s.setUserInstallations(context.Background(), aliceULID, []githubapp.UserInstallation{{ID: 1}, {ID: 2}, {ID: 2}, {ID: 0}})
	got, _ := us.ByULID(context.Background(), aliceULID)
	if !sameInstallations(got.GitHubInstallations, []int64{1, 2}) {
		t.Fatalf("after first set: %v; want [1 2] (9 dropped)", got.GitHubInstallations)
	}

	s.setUserInstallations(context.Background(), aliceULID, []githubapp.UserInstallation{{ID: 2}, {ID: 3}})
	got, _ = us.ByULID(context.Background(), aliceULID)
	if !sameInstallations(got.GitHubInstallations, []int64{2, 3}) {
		t.Fatalf("after second set: %v; want [2 3]", got.GitHubInstallations)
	}

	s.setUserInstallations(context.Background(), aliceULID, nil)
	got, _ = us.ByULID(context.Background(), aliceULID)
	if len(got.GitHubInstallations) != 0 {
		t.Fatalf("after empty set: %v; want none", got.GitHubInstallations)
	}
}

// TestSyncConfirmedOrgMemberships verifies the discovery-time membership
// sync: an org GitHub confirms the user is an admin of gets a member row; an
// org GitHub confirms only a plain membership of, an org whose installation
// the user merely sees (an outside collaborator) and personal installations
// get none; and an existing owner is never demoted.
func TestSyncConfirmedOrgMemberships(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	oms := registry.NewOrgMemberPostgresStore(sqlDB)
	aliceULID, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: aliceULID, Handle: "alice"}); err != nil {
		t.Fatal(err)
	}
	for _, org := range []registry.OrgNamespace{
		{Handle: "acme", GitHubOwner: "acme", InstallationID: 42, CreatedByULID: "someone"},
		{Handle: "collab", GitHubOwner: "collab", InstallationID: 43, CreatedByULID: "someone"},
		{Handle: "plain", GitHubOwner: "plain", InstallationID: 44, CreatedByULID: "someone"},
		{Handle: "other", GitHubOwner: "other", InstallationID: 99, CreatedByULID: "someone"},
	} {
		if err := ons.Add(context.Background(), org); err != nil {
			t.Fatal(err)
		}
	}
	provider := &redirectInstallProvider{members: map[string]bool{"acme": true, "other": true}, plainMembers: map[string]bool{"plain": true}}
	s := &Server{users: us, orgNamespaces: ons, orgMembers: oms, ghAppProvider: provider}
	insts := []githubapp.UserInstallation{
		{ID: 7, Account: "alice", AccountType: "User"},
		{ID: 42, Account: "acme", AccountType: githubapp.AccountTypeOrganization},
		{ID: 43, Account: "collab", AccountType: githubapp.AccountTypeOrganization},
		{ID: 44, Account: "plain", AccountType: githubapp.AccountTypeOrganization},
	}

	s.syncConfirmedOrgMemberships(context.Background(), aliceULID, "user-token", insts)
	m, ok := oms.Get(context.Background(), "acme", aliceULID)
	if !ok {
		t.Fatal("sync should have created acme membership")
	}
	if m.Role != registry.OrgRoleMember {
		t.Errorf("synced role: got %q, want %q", m.Role, registry.OrgRoleMember)
	}
	if _, ok := oms.Get(context.Background(), "collab", aliceULID); ok {
		t.Error("an outside collaborator became a collab org member")
	}
	if _, ok := oms.Get(context.Background(), "plain", aliceULID); ok {
		t.Error("a plain GitHub org member joined the plain org")
	}
	if _, ok := oms.Get(context.Background(), "other", aliceULID); ok {
		t.Error("sync must not add membership for orgs outside the installation list")
	}

	// A member promoted to owner must NOT be downgraded when sync runs again.
	if changed, err := oms.SetRoleGuarded(context.Background(), "acme", aliceULID, registry.OrgRoleOwner, true); err != nil || !changed {
		t.Fatalf("promote alice: changed=%v err=%v", changed, err)
	}
	s.syncConfirmedOrgMemberships(context.Background(), aliceULID, "user-token", insts)
	m, _ = oms.Get(context.Background(), "acme", aliceULID)
	if m.Role != registry.OrgRoleOwner {
		t.Errorf("re-sync downgraded role: got %q, want %q", m.Role, registry.OrgRoleOwner)
	}
	if got, err := oms.CountByOrg(context.Background(), "acme"); err != nil || got != 1 {
		t.Errorf("expected 1 acme member, got %d, err %v", got, err)
	}

	// Recording an import's installation joins no org by itself.
	bobULID, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: bobULID, Handle: "bob"}); err != nil {
		t.Fatal(err)
	}
	s.rememberGitHubInstallation(context.Background(), bobULID, 42)
	if _, ok := oms.Get(context.Background(), "acme", bobULID); ok {
		t.Error("recording an installation made bob an acme member")
	}
}
