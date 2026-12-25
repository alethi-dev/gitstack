package members

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// ---------------------------------------------------------------- fixtures

type fixture struct {
	t          *testing.T
	users      *users.PostgresStore
	repos      *registry.PostgresStore
	orgNS      *registry.OrgNamespacePostgresStore
	orgMembers *registry.OrgMemberPostgresStore
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	return &fixture{
		t:          t,
		users:      users.NewPostgresStore(sqlDB),
		repos:      registry.NewPostgresStore(sqlDB),
		orgNS:      registry.NewOrgNamespacePostgresStore(sqlDB),
		orgMembers: registry.NewOrgMemberPostgresStore(sqlDB),
	}
}

func (f *fixture) counter() Counter {
	return Counter{Repos: f.repos, Users: f.users, OrgMembers: f.orgMembers}
}

// user adds a user and returns its ULID. Every collaborator in these tests
// is a real user: a grant to an unknown user grants nothing.
func (f *fixture) user(handle string) string {
	f.t.Helper()
	ulid := ulidFor(handle)
	if err := f.users.Add(context.Background(), users.User{ULID: ulid, Handle: handle, CreatedAt: "t"}); err != nil {
		f.t.Fatalf("add user %s: %v", handle, err)
	}
	return ulid
}

func (f *fixture) admin(handle string) string {
	f.t.Helper()
	ulid := ulidFor(handle)
	if err := f.users.Add(context.Background(), users.User{ULID: ulid, Handle: handle, CreatedAt: "t", IsAdmin: true}); err != nil {
		f.t.Fatalf("add admin %s: %v", handle, err)
	}
	return ulid
}

// ulidFor derives a stable, collision-free 26-char ULID from a handle by
// hex-encoding it: hex digits are all valid Crockford base32, which the
// handle's own letters are not (i, l, o, u are excluded).
func ulidFor(handle string) string {
	base := "01J" + strings.ToUpper(hex.EncodeToString([]byte(handle)))
	for len(base) < 26 {
		base += "0"
	}
	return base[:26]
}

// repo seeds a registry row and grants the given handles their roles on it.
func (f *fixture) repo(ns, name string, vis registry.Visibility, ownerULID string, owners, writers, readers []string) {
	f.t.Helper()
	if err := f.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID(ns, name),
		Namespace: ns, Name: name, OwnerULID: ownerULID,
		CreatedAt: "t", Visibility: vis, DefaultBranch: "main",
	}); err != nil {
		f.t.Fatalf("create repo %s/%s: %v", ns, name, err)
	}
	for _, g := range []struct {
		handles []string
		role    registry.Role
	}{{owners, registry.RoleOwner}, {writers, registry.RoleWrite}, {readers, registry.RoleRead}} {
		for _, h := range g.handles {
			if err := f.repos.SetGrant(context.Background(), ns, name, ulidFor(h), g.role, ""); err != nil && !errors.Is(err, registry.ErrOwnerGrant) {
				f.t.Fatalf("grant %s on %s/%s: %v", h, ns, name, err)
			}
		}
	}
}

func (f *fixture) org(handle string) {
	f.t.Helper()
	if err := f.orgNS.Add(context.Background(), registry.OrgNamespace{Handle: handle, CreatedAt: "t"}); err != nil {
		f.t.Fatalf("add org %s: %v", handle, err)
	}
}

func (f *fixture) orgMember(org, handle string) string {
	f.t.Helper()
	ulid := f.user(handle)
	if err := f.orgMembers.Upsert(context.Background(), registry.OrgMember{
		OrgHandle: org, UserULID: ulid, Role: registry.OrgRoleMember, CreatedAt: "t",
	}); err != nil {
		f.t.Fatalf("add org member %s: %v", handle, err)
	}
	return ulid
}

func handles(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return out
}

func countMembers(t *testing.T, c Counter, ns string) int {
	t.Helper()
	set, err := c.NamespaceMembers(context.Background(), ns)
	if err != nil {
		t.Fatalf("NamespaceMembers(%s): %v", ns, err)
	}
	return len(set)
}

// ------------------------------------------------------------------- tests

// The whole point of the namespace-wide cap: two private repos that each fit
// under the cap can still put more distinct accounts into the namespace than
// the plan sells. A per-repo count sees 6 here; the namespace sees 10.
func TestNamespaceMembers_UnionsAcrossPrivateRepos(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	for _, h := range handles("c", 9) {
		f.user(h)
	}
	f.repo("alice", "repoa", registry.VisibilityPrivate, alice, nil, handles("c", 5), nil)
	f.repo("alice", "repob", registry.VisibilityPrivate, alice, nil, handles("c", 9)[5:], nil)

	if got := countMembers(t, f.counter(), "alice"); got != 10 {
		t.Fatalf("namespace members = %d; want 10 (owner + c0..c8 across two private repos)", got)
	}
}

// Every member above 1 here comes from a grant on the repo.
func TestNamespaceMembers_CountsGrants(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	for _, h := range handles("w", 4) {
		f.user(h)
	}
	f.repo("alice", "secret", registry.VisibilityPrivate, alice, nil, handles("w", 4), nil)
	if got := countMembers(t, f.counter(), "alice"); got != 5 {
		t.Fatalf("namespace members = %d; want 5 (owner + 4 granted writers)", got)
	}
}

func TestNamespaceMembers_ReadersConsumeASlot(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	for _, h := range handles("r", 4) {
		f.user(h)
	}
	f.repo("alice", "secret", registry.VisibilityPrivate, alice, nil, nil, handles("r", 4))

	if got := countMembers(t, f.counter(), "alice"); got != 5 {
		t.Fatalf("namespace members = %d; want 5 (owner + 4 readers)", got)
	}
}

// authz.isOrgMember grants read+write on every org private repo with no
// collab-list entry at all, so a count that walks only grants sees 1 here and
// would let a Pro org hold 10 org members plus 9 collaborators under a cap the
// product calls 10.
func TestNamespaceMembers_CountsOrgMembersWithoutCollabEntry(t *testing.T) {
	f := newFixture(t)
	f.org("acme")
	var first string
	for i, h := range handles("m", 10) {
		ulid := f.orgMember("acme", h)
		if i == 0 {
			first = ulid
		}
	}
	// No collab entries anywhere: the repo has no grants.
	f.repo("acme", "secret", registry.VisibilityPrivate, first, nil, nil, nil)

	got := countMembers(t, f.counter(), "acme")
	if got != 10 {
		t.Fatalf("namespace members = %d; want 10 (org members with no collab entry)", got)
	}
	// And the cap therefore bites: an 11th distinct account is refused on Pro.
	if plans.For(plans.TierPro).AllowsAnotherMember(got) {
		t.Error("Pro org at 10 org members must refuse an 11th distinct collaborator")
	}
}

// Two enforcement points, both inside the counting function: the per-repo
// loop skips non-private repos, and the org-member block is gated on the
// namespace having a private repo. Deleting the visibility filter turns this
// red at 51.
func TestNamespaceMembers_PublicReposNeverCount(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	for _, h := range handles("p", 50) {
		f.user(h)
	}
	f.repo("alice", "secret", registry.VisibilityPrivate, alice, nil, nil, nil)
	f.repo("alice", "docs", registry.VisibilityPublic, alice, nil, handles("p", 50), nil)

	if got := countMembers(t, f.counter(), "alice"); got != 1 {
		t.Fatalf("namespace members = %d; want 1 (50 public collaborators must not count)", got)
	}
}

// A public-only org sells no private access, so its members are not members
// in the billed sense. seatQuotaExceeded still guards its add-member surface.
func TestNamespaceMembers_PublicOnlyOrgDoesNotCountOrgMembers(t *testing.T) {
	f := newFixture(t)
	f.org("acme")
	var first string
	for i, h := range handles("m", 12) {
		ulid := f.orgMember("acme", h)
		if i == 0 {
			first = ulid
		}
	}
	f.repo("acme", "docs", registry.VisibilityPublic, first, nil, nil, nil)

	if got := countMembers(t, f.counter(), "acme"); got != 0 {
		t.Fatalf("namespace members = %d; want 0 (org has no private repo)", got)
	}
}

// Site admins are staff, not billable members, and they reach every repo
// through authz's admin bypass. Filtered explicitly rather than assumed
// absent from the grant lists.
func TestNamespaceMembers_SiteAdminNotCounted(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	f.user("bob")
	f.admin("staff")
	f.repo("alice", "secret", registry.VisibilityPrivate, alice, nil, []string{"bob", "staff"}, nil)

	set, err := f.counter().NamespaceMembers(context.Background(), "alice")
	if err != nil {
		t.Fatalf("NamespaceMembers: %v", err)
	}
	if len(set) != 2 {
		t.Fatalf("namespace members = %d; want 2 (owner + bob; the site admin is staff)", len(set))
	}
	if _, ok := set[ulidFor("staff")]; ok {
		t.Error("site admin consumed a member slot")
	}
}

// badPathRepos yields a row whose bare path cannot be resolved. Embedding the
// interface keeps the stub to the one method the counter calls.
type failingRepos struct{ registry.Store }

func (failingRepos) ListByNamespace(context.Context, string) ([]registry.Repo, error) {
	return nil, errors.New("database is locked")
}

// FAIL OPEN. A failed repo read returns the best-effort set AND an error;
// callers read a non-nil error as "allow". Never lock a namespace out of
// writes because a read failed.
func TestNamespaceMembers_FailsOpenOnReadError(t *testing.T) {
	f := newFixture(t)
	f.user("alice")

	c := f.counter()
	c.Repos = failingRepos{}
	set, err := c.NamespaceMembers(context.Background(), "alice")
	if err == nil {
		t.Fatal("a failed repo read returned a nil error; the caller would trust an under-count")
	}
	// Best effort, not nothing: the owner is still known.
	if _, ok := set[ulidFor("alice")]; !ok {
		t.Errorf("best-effort set lost the namespace owner: %v", set)
	}
	// The count is an under-count, which is exactly why the error must be
	// honoured rather than the number.
	if plans.For(plans.TierFree).AllowsAnotherMember(len(set)) != true {
		t.Error("precondition: the under-count would otherwise look like room to spare")
	}
}

// The go-private gate checks the union with the repo being flipped counted as
// private — otherwise the scan skips it (it is still public) and the gate
// would approve a flip that immediately breaches the cap.
func TestNamespaceMembersWith_CountsTheRepoBeingFlippedPrivate(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	for _, h := range handles("p", 5) {
		f.user(h)
	}
	f.repo("alice", "docs", registry.VisibilityPublic, alice, nil, handles("p", 5), nil)

	if got := countMembers(t, f.counter(), "alice"); got != 1 {
		t.Fatalf("baseline members = %d; want 1 while docs is public", got)
	}
	flipping := &registry.Repo{
		ID:        repotest.ID("alice", "docs"),
		Namespace: "alice", Name: "docs", OwnerULID: alice,
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{ulidFor("p0"), ulidFor("p1"), ulidFor("p2"), ulidFor("p3"), ulidFor("p4")},
	}
	set, err := f.counter().NamespaceMembersWith(context.Background(), "alice", flipping)
	if err != nil {
		t.Fatalf("NamespaceMembersWith: %v", err)
	}
	if len(set) != 6 {
		t.Fatalf("members with docs private = %d; want 6", len(set))
	}
}

// An org whose only private repo is the one being flipped must start counting
// its org members at the same moment.
func TestNamespaceMembersWith_OrgMembersStartCountingOnTheFirstPrivateRepo(t *testing.T) {
	f := newFixture(t)
	f.org("acme")
	var first string
	for i, h := range handles("m", 4) {
		ulid := f.orgMember("acme", h)
		if i == 0 {
			first = ulid
		}
	}
	f.repo("acme", "docs", registry.VisibilityPublic, first, nil, nil, nil)

	if got := countMembers(t, f.counter(), "acme"); got != 0 {
		t.Fatalf("baseline members = %d; want 0 while the org is public-only", got)
	}
	flipping := &registry.Repo{
		ID:        repotest.ID("acme", "docs"),
		Namespace: "acme", Name: "docs", OwnerULID: first,
		Visibility: registry.VisibilityPrivate,
	}
	set, err := f.counter().NamespaceMembersWith(context.Background(), "acme", flipping)
	if err != nil {
		t.Fatalf("NamespaceMembersWith: %v", err)
	}
	if len(set) != 4 {
		t.Fatalf("members with docs private = %d; want 4 (the org's members)", len(set))
	}
}

func TestRepoUsers(t *testing.T) {
	got := RepoUsers(&registry.Repo{
		OwnerULID:    "owner",
		OwnerCollabs: []string{"a"},
		WriteCollabs: []string{"b", "a"},
		ReadCollabs:  []string{"c", ""},
	})
	want := map[string]struct{}{"owner": {}, "a": {}, "b": {}, "c": {}}
	if len(got) != len(want) {
		t.Fatalf("RepoUsers = %v; want %v", got, want)
	}
	for u := range want {
		if _, ok := got[u]; !ok {
			t.Errorf("RepoUsers missing %q", u)
		}
	}
}
