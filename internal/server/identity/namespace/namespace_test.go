package namespace

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

type fakeUsers struct{ byHandle map[string]*users.User }

func (f fakeUsers) ByHandle(ctx context.Context, h string) (*users.User, bool) {
	u, ok := f.byHandle[h]
	return u, ok
}

func (f fakeUsers) ByULID(ctx context.Context, id string) (*users.User, bool) {
	for _, u := range f.byHandle {
		if u.ULID == id {
			return u, true
		}
	}
	return nil, false
}

func (f fakeUsers) ByULIDs(ctx context.Context, ids []string) (map[string]*users.User, error) {
	out := map[string]*users.User{}
	for _, id := range ids {
		if u, ok := f.ByULID(ctx, id); ok {
			out[id] = u
		}
	}
	return out, nil
}

// fakeRepos is a minimal RepoLister: rows is the registry; err (when set)
// simulates a failed read, which the occupied-namespace guard must treat as
// a refusal, never as "no repos".
type fakeRepos struct {
	rows []registry.Repo
	err  error
}

func (f fakeRepos) ListByNamespace(ctx context.Context, ns string) ([]registry.Repo, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []registry.Repo
	for _, r := range f.rows {
		if r.Namespace == ns {
			out = append(out, r)
		}
	}
	return out, nil
}

type fakeOrgNS struct {
	byHandle map[string]*registry.OrgNamespace
}

func (f fakeOrgNS) ByHandle(ctx context.Context, h string) (*registry.OrgNamespace, bool) {
	n, ok := f.byHandle[h]
	return n, ok
}

func TestResolve_User(t *testing.T) {
	us := fakeUsers{byHandle: map[string]*users.User{
		"alice": {ULID: "u1", Handle: "alice", DisplayName: "Alice", GitHubAvatarURL: "http://a"},
	}}
	ons := fakeOrgNS{byHandle: map[string]*registry.OrgNamespace{}}
	got, ok := Resolve(context.Background(), us, ons, "alice")
	if !ok || got.Kind != "user" || got.UserULID != "u1" || got.DisplayName != "Alice" {
		t.Fatalf("user resolve mismatch: %+v ok=%v", got, ok)
	}
}

func TestResolve_Org(t *testing.T) {
	us := fakeUsers{byHandle: map[string]*users.User{}}
	ons := fakeOrgNS{byHandle: map[string]*registry.OrgNamespace{
		"alethi-dev": {Handle: "alethi-dev", DisplayName: "alethi-dev", InstallationID: 42, AvatarURL: "http://o"},
	}}
	got, ok := Resolve(context.Background(), us, ons, "alethi-dev")
	if !ok || got.Kind != "org" || got.InstallationID != 42 || got.AvatarURL != "http://o" {
		t.Fatalf("org resolve mismatch: %+v ok=%v", got, ok)
	}
}

func TestResolve_Missing(t *testing.T) {
	us := fakeUsers{byHandle: map[string]*users.User{}}
	ons := fakeOrgNS{byHandle: map[string]*registry.OrgNamespace{}}
	if _, ok := Resolve(context.Background(), us, ons, "ghost"); ok {
		t.Fatal("missing namespace should not resolve")
	}
}

// fakeOrgMembers is a minimal OrgMemberStore that records SeedOwner calls and
// lets tests inject the CountOwners result.
type fakeOrgMembers struct {
	countOwners    int
	countOwnersErr error
	seedCalls      int
}

func (f *fakeOrgMembers) Upsert(context.Context, registry.OrgMember) error { return nil }
func (f *fakeOrgMembers) SeedOwner(ctx context.Context, orgHandle, userULID, createdAt string) error {
	f.seedCalls++
	return nil
}
func (f *fakeOrgMembers) Remove(ctx context.Context, orgHandle, userULID string) error { return nil }
func (f *fakeOrgMembers) Get(ctx context.Context, orgHandle, userULID string) (*registry.OrgMember, bool) {
	return nil, false
}
func (f *fakeOrgMembers) ListByOrg(context.Context, string) []registry.OrgMember { return nil }
func (f *fakeOrgMembers) ListByOrgChecked(context.Context, string) ([]registry.OrgMember, error) {
	return nil, nil
}
func (f *fakeOrgMembers) RemovalOnRecord(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeOrgMembers) OrgHandlesFor(context.Context, string) []string  { return nil }
func (f *fakeOrgMembers) CountByOrg(context.Context, string) (int, error) { return 0, nil }

// Stubs for interface methods later slices add; extra methods are harmless at
// this slice and keep the fake compiling at the batch boundary.
func (f *fakeOrgMembers) MembershipsFor(context.Context, string) map[string]string { return nil }
func (f *fakeOrgMembers) Insert(context.Context, registry.OrgMember) (bool, error) { return true, nil }
func (f *fakeOrgMembers) SetRoleGuarded(ctx context.Context, orgHandle, userULID, role string, actorIsOwner bool) (bool, error) {
	return true, nil
}
func (f *fakeOrgMembers) RemoveGuarded(ctx context.Context, orgHandle, userULID string, actorIsOwner bool) (bool, error) {
	return true, nil
}

func (f *fakeOrgMembers) RemoveGitHubSourced(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeOrgMembers) GitHubSourced(context.Context, string) ([]registry.OrgMember, error) {
	return nil, nil
}

func (f *fakeOrgMembers) CountOwners(context.Context, string) (int, error) {
	return f.countOwners, f.countOwnersErr
}

// TestHealOwnerlessOrg_FailsClosedOnCountError verifies the heal never seeds
// an owner when the owner-count read fails: seeding is a privilege escalation
// and must not run off an uncertain (error-swallowed) "zero owners" read.
func TestHealOwnerlessOrg_FailsClosedOnCountError(t *testing.T) {
	org := &registry.OrgNamespace{Handle: "acme", CreatedByULID: "alice", CreatedAt: "2026-01-01T00:00:00Z"}
	us := fakeUsers{byHandle: map[string]*users.User{
		"alice": {ULID: "alice", Handle: "alice"},
	}}

	oms := &fakeOrgMembers{countOwnersErr: errors.New("disk I/O error")}
	healOwnerlessOrg(context.Background(), oms, us, org)
	if oms.seedCalls != 0 {
		t.Fatalf("heal seeded owner despite CountOwners error: %d SeedOwner calls", oms.seedCalls)
	}

	// Owned org: no heal either.
	oms = &fakeOrgMembers{countOwners: 1}
	healOwnerlessOrg(context.Background(), oms, us, org)
	if oms.seedCalls != 0 {
		t.Fatalf("heal seeded owner for an org that already has one: %d SeedOwner calls", oms.seedCalls)
	}

	// Guard that the fake exercises the real path: a confirmed zero-owner
	// count with a still-existing creator does heal.
	oms = &fakeOrgMembers{countOwners: 0}
	healOwnerlessOrg(context.Background(), oms, us, org)
	if oms.seedCalls != 1 {
		t.Fatalf("confirmed ownerless org not healed: %d SeedOwner calls", oms.seedCalls)
	}
}

// TestHealOwnerlessOrg_SkipsDeletedCreator verifies the heal never re-seeds a
// creator who no longer exists in the users store: deleting a user removes
// their membership rows (including a last-owner row), and re-seeding the
// deleted ULID would recreate the orphaned row that cleanup just removed.
func TestHealOwnerlessOrg_SkipsDeletedCreator(t *testing.T) {
	org := &registry.OrgNamespace{Handle: "acme", CreatedByULID: "alice", CreatedAt: "2026-01-01T00:00:00Z"}
	us := fakeUsers{byHandle: map[string]*users.User{}} // creator deleted

	oms := &fakeOrgMembers{countOwners: 0}
	healOwnerlessOrg(context.Background(), oms, us, org)
	if oms.seedCalls != 0 {
		t.Fatalf("heal re-seeded a deleted creator: %d SeedOwner calls", oms.seedCalls)
	}
}

// racingOrgNS simulates losing the org-creation race: ByHandle misses, but by
// the time Add runs a concurrent EnsureOrg has inserted the row, so Add fails
// with a primary-key constraint error and a re-read finds the winner's row.
type racingOrgNS struct {
	byHandle map[string]*registry.OrgNamespace
	winner   registry.OrgNamespace
}

func (f *racingOrgNS) ByHandle(ctx context.Context, h string) (*registry.OrgNamespace, bool) {
	n, ok := f.byHandle[h]
	return n, ok
}

func (f *racingOrgNS) Add(context.Context, registry.OrgNamespace) error {
	w := f.winner
	f.byHandle[w.Handle] = &w
	return errors.New("constraint failed: UNIQUE constraint failed: org_namespaces.handle")
}

func (f *racingOrgNS) Delete(context.Context, string) error { return nil }
func (f *racingOrgNS) SetGitHubOwner(context.Context, string, string, int64) error {
	return nil
}

func (f *racingOrgNS) All(ctx context.Context) []registry.OrgNamespace {
	out := make([]registry.OrgNamespace, 0, len(f.byHandle))
	for _, n := range f.byHandle {
		out = append(out, *n)
	}
	return out
}

// TestEnsureOrg_AddRaceLoserReturnsExistingOrg verifies that when two members
// import from a brand-new org concurrently, the loser of the Add race gets the
// now-existing row back instead of surfacing the constraint error as a 500.
func TestEnsureOrg_AddRaceLoserReturnsExistingOrg(t *testing.T) {
	winner := registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 42,
		CreatedByULID: "alice", CreatedAt: "2026-01-01T00:00:00Z",
	}
	ons := &racingOrgNS{byHandle: map[string]*registry.OrgNamespace{}, winner: winner}
	oms := &fakeOrgMembers{countOwners: 1} // winner already seeded its owner
	us := fakeUsers{byHandle: map[string]*users.User{}}

	got, err := EnsureOrg(context.Background(), ons, oms, us, fakeRepos{}, "acme", "", 0, 42, "bob")
	if err != nil {
		t.Fatalf("lost Add race must not error when the org exists: %v", err)
	}
	if got == nil || got.Handle != "acme" || got.CreatedByULID != "alice" {
		t.Fatalf("expected the winner's row back, got %+v", got)
	}
	// The org already has an owner, so the loser must not re-seed.
	if oms.seedCalls != 0 {
		t.Fatalf("race loser seeded an owner: %d SeedOwner calls", oms.seedCalls)
	}
}

// TestEnsureOrg_AddErrorWithoutRowStillFails verifies the race re-check does
// not swallow genuine Add failures: if the org is still absent after the
// failed Add, the error propagates.
func TestEnsureOrg_AddErrorWithoutRowStillFails(t *testing.T) {
	ons := &failingOrgNS{err: errors.New("disk full")}
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}

	_, err := EnsureOrg(context.Background(), ons, oms, us, fakeRepos{}, "acme", "", 0, 42, "bob")
	if err == nil || !errors.Is(err, ons.err) {
		t.Fatalf("Add failure with no existing row must propagate, got %v", err)
	}
	if oms.seedCalls != 0 {
		t.Fatalf("owner seeded despite failed create: %d SeedOwner calls", oms.seedCalls)
	}
}

type failingOrgNS struct{ err error }

func (f *failingOrgNS) ByHandle(context.Context, string) (*registry.OrgNamespace, bool) {
	return nil, false
}
func (f *failingOrgNS) Add(context.Context, registry.OrgNamespace) error { return f.err }
func (f *failingOrgNS) All(ctx context.Context) []registry.OrgNamespace  { return nil }
func (f *failingOrgNS) Delete(context.Context, string) error             { return f.err }
func (f *failingOrgNS) SetGitHubOwner(context.Context, string, string, int64) error {
	return f.err
}

// TestEnsureOrg_ReservedAndInvalidLogins verifies EnsureOrg surfaces the
// registry validation sentinels for GitHub org logins GitStack cannot host:
// callers map these to 4xx, not 500 (GitHub allows orgs named "settings").
func TestEnsureOrg_ReservedAndInvalidLogins(t *testing.T) {
	ons := &racingOrgNS{byHandle: map[string]*registry.OrgNamespace{}}
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}

	_, err := EnsureOrg(context.Background(), ons, oms, us, fakeRepos{}, "settings", "", 0, 42, "alice")
	if !errors.Is(err, registry.ErrReservedNamespace) {
		t.Fatalf("login %q: got %v, want ErrReservedNamespace", "settings", err)
	}

	_, err = EnsureOrg(context.Background(), ons, oms, us, fakeRepos{}, "-bad-", "", 0, 42, "alice")
	if !errors.Is(err, registry.ErrInvalidNS) {
		t.Fatalf("login %q: got %v, want ErrInvalidNS", "-bad-", err)
	}
}

// TestEnsureOrg_RefusesOccupiedNamespace verifies EnsureOrg fails closed when
// the org login matches a namespace that still holds repos but resolves to
// neither a user nor an org — a deleted account's residue. Claiming it
// would key every org member's read+write (and the seeded owner's admin) onto
// the leftover repos.
func TestEnsureOrg_RefusesOccupiedNamespace(t *testing.T) {
	ons := &racingOrgNS{byHandle: map[string]*registry.OrgNamespace{}}
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}} // "ghost" user deleted
	rps := fakeRepos{rows: []registry.Repo{{ID: repotest.ID("ghost", "legacy"), Namespace: "ghost", Name: "legacy", OwnerULID: "dead-ulid"}}}

	_, err := EnsureOrg(context.Background(), ons, oms, us, rps, "Ghost", "", 0, 42, "alice")
	if !errors.Is(err, ErrNamespaceOccupied) {
		t.Fatalf("occupied namespace: got %v, want ErrNamespaceOccupied", err)
	}
	if _, created := ons.ByHandle(context.Background(), "ghost"); created {
		t.Fatal("org namespace row was created despite the refusal")
	}
	if oms.seedCalls != 0 {
		t.Fatalf("owner seeded despite the refusal: %d SeedOwner calls", oms.seedCalls)
	}

	// An EXISTING org with repos under its own handle is untouched by the
	// guard: the occupied check only runs on the creation path.
	existing := &registry.OrgNamespace{Handle: "acme", CreatedByULID: "alice", CreatedAt: "t"}
	ons2 := &racingOrgNS{byHandle: map[string]*registry.OrgNamespace{"acme": existing}}
	oms2 := &fakeOrgMembers{countOwners: 1}
	got, err := EnsureOrg(context.Background(), ons2, oms2, us, fakeRepos{rows: []registry.Repo{{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api"}}}, "acme", "", 0, 42, "alice")
	if err != nil || got == nil || got.Handle != "acme" {
		t.Fatalf("existing org with own repos must resolve: got %+v, err %v", got, err)
	}
}

// TestEnsureOrg_FailsClosedOnRepoScanError verifies the occupied-namespace
// guard treats a failed registry read as a refusal, not as "no repos": a
// transient read failure must not let a GitHub org claim a namespace that
// may still hold a deleted account's repos.
func TestEnsureOrg_FailsClosedOnRepoScanError(t *testing.T) {
	ons := &racingOrgNS{byHandle: map[string]*registry.OrgNamespace{}}
	oms := &fakeOrgMembers{}
	us := fakeUsers{byHandle: map[string]*users.User{}}
	rps := fakeRepos{err: errors.New("disk I/O error")}

	_, err := EnsureOrg(context.Background(), ons, oms, us, rps, "ghost", "", 0, 42, "alice")
	if err == nil {
		t.Fatal("EnsureOrg claimed a namespace despite the failed repo scan")
	}
	if errors.Is(err, ErrNamespaceOccupied) {
		t.Fatalf("read failure surfaced as ErrNamespaceOccupied (a naming conflict): %v", err)
	}
	if _, created := ons.ByHandle(context.Background(), "ghost"); created {
		t.Fatal("org namespace row created despite the failed scan")
	}
	if oms.seedCalls != 0 {
		t.Fatalf("owner seeded despite the failed scan: %d SeedOwner calls", oms.seedCalls)
	}
}
