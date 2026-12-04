package namespace

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// storeOrgNS is a full OrgNamespaceStore that actually persists Add so a
// CreateOrg success can assert the row exists afterwards (racingOrgNS and
// failingOrgNS never keep an added row).
type storeOrgNS struct {
	byHandle map[string]*registry.OrgNamespace
}

func newStoreOrgNS() *storeOrgNS {
	return &storeOrgNS{byHandle: map[string]*registry.OrgNamespace{}}
}

func (f *storeOrgNS) ByHandle(ctx context.Context, h string) (*registry.OrgNamespace, bool) {
	n, ok := f.byHandle[h]
	return n, ok
}

func (f *storeOrgNS) Add(ctx context.Context, n registry.OrgNamespace) error {
	if _, ok := f.byHandle[n.Handle]; ok {
		return errors.New("UNIQUE constraint failed: org_namespaces.handle")
	}
	cp := n
	f.byHandle[n.Handle] = &cp
	return nil
}

func (f *storeOrgNS) Delete(context.Context, string) error { return nil }

func (f *storeOrgNS) SetGitHubOwner(_ context.Context, h, login string, githubID int64) error {
	if n, ok := f.byHandle[h]; ok && githubID != 0 && n.GitHubID == githubID {
		n.GitHubOwner = login
	}
	return nil
}

func (f *storeOrgNS) All(ctx context.Context) []registry.OrgNamespace {
	out := make([]registry.OrgNamespace, 0, len(f.byHandle))
	for _, n := range f.byHandle {
		out = append(out, *n)
	}
	return out
}

// TestCreateOrg_Success verifies a viewer who holds the org's installation
// materializes the namespace (lowercased handle), seeds themselves as owner,
// and gets the row back.
func TestCreateOrg_Success(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", GitHubInstallations: []int64{42}}

	got, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, viewer, "Acme", "https://avatars.githubusercontent.com/u/5?v=4", 5, 42)
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	if got == nil || got.Handle != "acme" {
		t.Fatalf("org = %+v; want handle acme", got)
	}
	if got.AvatarURL != "https://avatars.githubusercontent.com/u/5?v=4" || got.GitHubID != 5 {
		t.Errorf("org = %+v; want the GitHub org's avatar and id", got)
	}
	if got.InstallationID != 42 {
		t.Errorf("InstallationID = %d; want 42", got.InstallationID)
	}
	if got.CreatedByULID != "alice-ulid" {
		t.Errorf("CreatedByULID = %q; want alice-ulid", got.CreatedByULID)
	}
	if _, ok := ons.ByHandle(context.Background(), "acme"); !ok {
		t.Error("org namespace row was not persisted")
	}
	if oms.seedCalls != 1 {
		t.Fatalf("SeedOwner calls = %d; want 1", oms.seedCalls)
	}
}

// TestCreateOrg_RejectsNonMember verifies the membership gate: a non-admin who
// does not hold the installation is refused with ErrNotInstalled, and nothing
// is written. This is the invariant that a user can never materialize an org
// they have no GitHub relationship to.
func TestCreateOrg_RejectsNonMember(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", GitHubInstallations: []int64{7}}

	_, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, viewer, "acme", "", 0, 42)
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("got %v; want ErrNotInstalled", err)
	}
	if _, ok := ons.ByHandle(context.Background(), "acme"); ok {
		t.Error("org namespace row created for a non-member")
	}
	if oms.seedCalls != 0 {
		t.Fatalf("owner seeded for a non-member: %d SeedOwner calls", oms.seedCalls)
	}
}

// TestCreateOrg_NilViewerRejected guards the zero case: no viewer means no
// GitHub relationship, so the gate refuses rather than panicking.
func TestCreateOrg_NilViewerRejected(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}

	_, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, nil, "acme", "", 0, 42)
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("got %v; want ErrNotInstalled", err)
	}
}

// TestCreateOrg_SiteAdminBypass verifies a site admin may create the org even
// without holding the installation, mirroring the import path's admin bypass.
func TestCreateOrg_SiteAdminBypass(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}
	viewer := &users.User{ULID: "root-ulid", Handle: "root", IsAdmin: true} // no installations

	got, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, viewer, "acme", "", 0, 42)
	if err != nil {
		t.Fatalf("CreateOrg (site admin): %v", err)
	}
	if got == nil || got.Handle != "acme" {
		t.Fatalf("org = %+v; want handle acme", got)
	}
}

// TestCreateOrg_HandleCollision verifies a login that already belongs to a
// GitStack user is refused with ErrHandleCollision (the two handle spaces must
// not collide).
func TestCreateOrg_HandleCollision(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{
		"acme": {ULID: "user-acme", Handle: "acme"},
	}}
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", GitHubInstallations: []int64{42}}

	_, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, viewer, "acme", "", 0, 42)
	if !errors.Is(err, ErrHandleCollision) {
		t.Fatalf("got %v; want ErrHandleCollision", err)
	}
}

// TestCreateOrg_OccupiedNamespace verifies the orphan-repo occupancy guard
// (#133) still fires through CreateOrg: a login matching a deleted account's
// leftover repos is refused with ErrNamespaceOccupied.
func TestCreateOrg_OccupiedNamespace(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}
	rps := fakeRepos{rows: []registry.Repo{{ID: repotest.ID("ghost", "legacy"), Namespace: "ghost", Name: "legacy", OwnerULID: "dead"}}}
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", GitHubInstallations: []int64{42}}

	_, err := CreateOrg(context.Background(), ons, oms, us, rps, viewer, "Ghost", "", 0, 42)
	if !errors.Is(err, ErrNamespaceOccupied) {
		t.Fatalf("got %v; want ErrNamespaceOccupied", err)
	}
	if _, ok := ons.ByHandle(context.Background(), "ghost"); ok {
		t.Error("org namespace row created despite occupancy refusal")
	}
}

// TestCreateOrg_ReservedLogin verifies a reserved GitHub login (GitHub allows
// an org named "settings") surfaces the registry validation sentinel so the
// handler maps it to a friendly 4xx, not a 500.
func TestCreateOrg_ReservedLogin(t *testing.T) {
	ons := newStoreOrgNS()
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", GitHubInstallations: []int64{42}}

	for _, login := range []string{"settings", "demo", "hooks"} {
		_, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, viewer, login, "", 0, 42)
		if !errors.Is(err, registry.ErrReservedNamespace) {
			t.Fatalf("%s: got %v; want ErrReservedNamespace", login, err)
		}
	}
}

// TestCreateOrg_AlreadyExistsIdempotent verifies that creating an org that
// already exists (and already has an owner) returns the existing row without
// re-seeding, so a repeat create just navigates to it.
func TestCreateOrg_AlreadyExistsIdempotent(t *testing.T) {
	existing := &registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 42,
		CreatedByULID: "alice-ulid", CreatedAt: "2026-01-01T00:00:00Z",
	}
	ons := &storeOrgNS{byHandle: map[string]*registry.OrgNamespace{"acme": existing}}
	oms := &fakeOrgMembers{countOwners: 1} // already owned
	us := fakeUsers{byHandle: map[string]*users.User{}}
	viewer := &users.User{ULID: "alice-ulid", Handle: "alice", GitHubInstallations: []int64{42}}

	got, err := CreateOrg(context.Background(), ons, oms, us, fakeRepos{}, viewer, "acme", "", 0, 42)
	if err != nil {
		t.Fatalf("CreateOrg (idempotent): %v", err)
	}
	if got == nil || got.Handle != "acme" {
		t.Fatalf("org = %+v; want existing acme row", got)
	}
	if oms.seedCalls != 0 {
		t.Fatalf("re-seeded an already-owned org: %d SeedOwner calls", oms.seedCalls)
	}
}
