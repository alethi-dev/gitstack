package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/members"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The member gates are namespace-wide now, so their fixtures need what a
// namespace-wide count reads: real bare repos carrying owners.toml, a users
// store the principals resolve against, and a registry the namespace scan can
// list. These helpers build exactly that.

// staffULID is the site-admin fixture. Crockford base32, like every ULID the
// users store accepts.
const staffULID = "01J00000000000000000005TAF"

// collabUser returns the nth test collaborator (c0, c1, ...).
func collabUser(n int) users.User {
	return users.User{
		ULID:      fmt.Sprintf("01J0000000000000000000C%03d", n)[:26],
		Handle:    fmt.Sprintf("c%d", n),
		CreatedAt: "t",
	}
}

func collabUsers(from, to int) []users.User {
	out := make([]users.User, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, collabUser(i))
	}
	return out
}

func collabHandles(from, to int) []string {
	out := make([]string, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, collabUser(i).Handle)
	}
	return out
}

// seedPrivateRepoWithWriters registers a private repo AND commits an
// owners.toml naming writers onto its default branch, which is the only place
// grants live.
func seedPrivateRepoWithWriters(t *testing.T, srv *Server, ns, name, owner string, writers []string) {
	t.Helper()
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID(ns, name),
		Namespace: ns, Name: name, OwnerULID: owner,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("seed repo %s/%s: %v", ns, name, err)
	}
	body := ""
	if len(writers) > 0 {
		body = "writers = [\"" + strings.Join(writers, "\", \"") + "\"]\n"
	}
	mustSeedGrants(t, srv, ns, name, body)
}

// hydratedRepo is the record the authz middleware hands the gate: the
// registry row, which carries its grants.
func hydratedRepo(t *testing.T, srv *Server, ns, name string) *registry.Repo {
	t.Helper()
	rec, ok := srv.repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("repo %s/%s not in registry", ns, name)
	}
	return rec
}

// proMemberServer is a plan-enforcing server on Pro with alice as the
// namespace owner and every collaborator in c0..cMax registered.
func proMemberServer(t *testing.T, maxCollab int) (*Server, users.User) {
	t.Helper()
	alice := aliceUser()
	all := append([]users.User{alice}, collabUsers(0, maxCollab)...)
	srv, _ := newServerWithUsersAndRepos(t, all, nil)
	enforcePlans(t, srv)
	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	return srv, alice
}

// THE semantic change in this stack. repoA and repoB each fit under Pro's
// 10-member cap on their own (6 members each), but between them the namespace
// holds 10 distinct accounts. The per-repo gate this replaces looked only at
// repoB, saw 6, and waved through an 11th account.
func TestCollabQuotaExceeded_NamespaceWideOnPro(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, alice := proMemberServer(t, 10)
	// repoA: alice + c1..c5 = 6 members.
	seedPrivateRepoWithWriters(t, srv, "alice", "repoa", alice.ULID, collabHandles(1, 5))
	// repoB: alice + c5..c9 = 6 members, c5 shared with repoA.
	seedPrivateRepoWithWriters(t, srv, "alice", "repob", alice.ULID, collabHandles(5, 9))

	// Precondition: the namespace really is at the cap while repoB alone is not.
	set, err := srv.memberCounter().NamespaceMembers(ctx, "alice")
	if err != nil {
		t.Fatalf("NamespaceMembers: %v", err)
	}
	// Errorf, not Fatalf: a wrong count here must not hide the gate assertion
	// below, which is the behaviour this test is named for.
	if len(set) != 10 {
		t.Errorf("namespace members = %d; want 10 (alice + c1..c9)", len(set))
	}
	repoB := hydratedRepo(t, srv, "alice", "repob")
	if got := len(repoB.WriteCollabs) + 1; got != 6 {
		t.Errorf("repob members = %d; want 6 (a per-repo gate would see room to spare)", got)
	}

	if !srv.collabQuotaExceeded(ctx, repoB, collabUser(10).ULID) {
		t.Error("an 11th distinct account in the namespace must be refused on Pro, " +
			"even though repob alone is only at 6 of 10")
	}
}

// The other half of namespace-wide counting: a member already inside the
// namespace costs nothing to add to a second repo. Repob here is at the cap on
// its own, which is exactly the case the per-repo gate refused.
func TestCollabQuotaExceeded_ExistingNamespaceMemberIsFree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, alice := proMemberServer(t, 11)
	// repoA: alice + c1..c9 = 10 members.
	seedPrivateRepoWithWriters(t, srv, "alice", "repoa", alice.ULID, collabHandles(1, 9))
	// repoB: alice + c1..c8 + c10 = 10 members. c9 is a namespace member who
	// has repoA but not repoB.
	seedPrivateRepoWithWriters(t, srv, "alice", "repob", alice.ULID,
		append(collabHandles(1, 8), collabUser(10).Handle))

	repoB := hydratedRepo(t, srv, "alice", "repob")
	if got := len(repoB.WriteCollabs) + 1; got != 10 {
		t.Fatalf("repob members = %d; want 10 (at the Pro cap on its own)", got)
	}

	// c9 already has access to the namespace's private source through repoA,
	// so granting repob costs no new slot.
	if srv.collabQuotaExceeded(ctx, repoB, collabUser(9).ULID) {
		t.Error("granting repob to someone who already has repoa must consume no member slot")
	}
	// Control: a genuinely new account is still refused, so the allowance
	// above is about membership, not about the gate being off.
	if !srv.collabQuotaExceeded(ctx, repoB, collabUser(11).ULID) {
		t.Error("a brand new account must still be refused")
	}
}

// Site admins are staff. They neither consume a member slot nor get refused
// one, and the exclusion is explicit rather than an assumption that they never
// appear in a grant list.
func TestCollabQuotaExceeded_SiteAdminIsNotAMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, alice := proMemberServer(t, 9)
	staff := users.User{ULID: staffULID, Handle: "staff", CreatedAt: "t", IsAdmin: true}
	if err := srv.users.Add(ctx, staff); err != nil {
		t.Fatalf("add admin: %v", err)
	}
	// alice + c1..c8 + staff. Nine billable members plus one staff account, so
	// a count that treated staff as a member would read 10 and refuse.
	seedPrivateRepoWithWriters(t, srv, "alice", "repoa", alice.ULID,
		append(collabHandles(1, 8), staff.Handle))
	rec := hydratedRepo(t, srv, "alice", "repoa")
	if _, granted := membersOf(rec)[staff.ULID]; !granted {
		t.Fatal("precondition: the admin must actually hold a grant on the repo")
	}

	set := mustMembers(t, srv, "alice")
	if _, counted := set[staff.ULID]; counted {
		t.Errorf("site admin %s consumed a member slot", staff.ULID)
	}
	if len(set) != 9 {
		t.Fatalf("namespace members = %d; want 9 (alice + c1..c8; staff is not a member)", len(set))
	}
	// So a 10th billable account still fits...
	if srv.collabQuotaExceeded(ctx, rec, collabUser(9).ULID) {
		t.Error("staff must not consume the slot a real member needs")
	}
	// ...and granting the admin access is never gated, whatever the count.
	if srv.collabQuotaExceeded(ctx, rec, staff.ULID) {
		t.Error("granting a site admin access must never be gated by the member cap")
	}
}

// membersOf is the explicit grant set on one record, for preconditions.
func membersOf(rec *registry.Repo) map[string]struct{} {
	return members.RepoUsers(rec)
}

func mustMembers(t *testing.T, srv *Server, ns string) map[string]struct{} {
	t.Helper()
	set, err := srv.memberCounter().NamespaceMembers(context.Background(), ns)
	if err != nil {
		t.Fatalf("NamespaceMembers(%s): %v", ns, err)
	}
	return set
}

// Public participation must never consume a member slot, and the namespace
// scan must not leak another namespace's repos in.
func TestNamespaceMemberCount_SkipsPublicAndOtherNamespaces(t *testing.T) {
	t.Parallel()
	srv, alice := proMemberServer(t, 50)
	seedPrivateRepoWithWriters(t, srv, "alice", "secret", alice.ULID, nil)
	if err := srv.repos.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", "docs"), Namespace: "alice", Name: "docs", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPublic, DefaultBranch: "main"}); err != nil {
		t.Fatalf("seed public repo: %v", err)
	}
	mustSeedGrants(t, srv, "alice", "docs",
		"writers = [\""+strings.Join(collabHandles(1, 50), "\", \"")+"\"]\n")
	seedPrivateRepoWithWriters(t, srv, "bob", "other", "01J000000000000000000B0B0", nil)

	if got := mustCountMembers(t, srv, "alice"); got != 1 {
		t.Fatalf("member count(alice) = %d; want 1 (50 public collaborators never count)", got)
	}
}

// mustCountMembers is the namespace member count through the real counter.
// It used to be reached via httpapi.Server.NamespaceMemberCount, which
// existed only to satisfy billing.UsageSource; #223 removed the count from
// that interface, so the tests call the counter directly. Counter.Count went
// with the cache in #237, so the set is measured rather than counted for us.
func mustCountMembers(t *testing.T, srv *Server, ns string) int {
	t.Helper()
	set, err := srv.memberCounter().NamespaceMembers(context.Background(), ns)
	if err != nil {
		t.Fatalf("member count(%s): %v", ns, err)
	}
	return len(set)
}

// LOAD-BEARING. Every other test of this rule injects the count through a
// fake, which is precisely why the dead per-repo count survived review. This
// one drives the namespace-wide cap over a real registry and real bare repos.
//
// The ASSERTION here inverted with #223: 11 union members on a Pro namespace
// used to make it read-only, and now must not. The count itself is unchanged,
// and so is the refusal it produces at the member-add gate — only the blast
// radius moved. The push-still-works half of the same rule is
// TestPushAllowedWhenNamespaceOverMemberCap.
func TestOverProMemberCapRefusesTheAddNotTheWholeNamespace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, alice := proMemberServer(t, 11)
	// alice + c1..c5 and alice + c6..c10: 11 distinct accounts across the
	// namespace, one over Pro's cap, while neither repo exceeds it alone.
	seedPrivateRepoWithWriters(t, srv, "alice", "repoa", alice.ULID, collabHandles(1, 5))
	seedPrivateRepoWithWriters(t, srv, "alice", "repob", alice.ULID, collabHandles(6, 10))

	if got := mustCountMembers(t, srv, "alice"); got != 11 {
		t.Fatalf("member count = %d; want 11", got)
	}
	if !srv.NamespaceWritable(ctx, "alice") {
		t.Error("a Pro namespace with 11 union members must stay writable (#223)")
	}
	if !srv.collabQuotaExceeded(ctx, hydratedRepo(t, srv, "alice", "repob"), collabUser(11).ULID) {
		t.Error("the member cap must still refuse a 12th account")
	}

	// Drop back to 9 members and the add is allowed again, through the same
	// real path — so the refusal above is about the count, not about the
	// fixture being broken. (Ten would still refuse: the cap is ten members,
	// so an eleventh is one too many.)
	mustSeedGrants(t, srv, "alice", "repob",
		"writers = [\""+strings.Join(collabHandles(6, 8), "\", \"")+"\"]\n")
	if got := mustCountMembers(t, srv, "alice"); got != 9 {
		t.Fatalf("member count after removing two = %d; want 9", got)
	}
	if srv.collabQuotaExceeded(ctx, hydratedRepo(t, srv, "alice", "repob"), collabUser(11).ULID) {
		t.Error("a Pro namespace at 9 members must allow the 10th")
	}
	if !srv.NamespaceWritable(ctx, "alice") {
		t.Error("under the cap the namespace must stay writable too")
	}
}

// The org half of the union: authz.isOrgMember grants read+write on every org
// private repo with no collab entry at all, so a count that walked grants
// alone would let a Pro org hold its 10 members plus 9 collaborators.
func TestCollabQuotaExceeded_OrgMembersConsumeSlots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice := aliceUser()
	all := append([]users.User{alice}, collabUsers(0, 12)...)
	srv, _ := newServerWithUsersAndRepos(t, all, nil)
	enforcePlans(t, srv)
	if err := srv.plans.Set(ctx, "acme", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	orgNS := registry.NewOrgNamespaceSQLiteStore(srv.sqlDB)
	orgMembers := registry.NewOrgMemberSQLiteStore(srv.sqlDB)
	if err := orgNS.Add(ctx, registry.OrgNamespace{Handle: "acme", CreatedByULID: alice.ULID, CreatedAt: "t"}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	for i := 0; i <= 9; i++ {
		if err := orgMembers.Upsert(ctx, registry.OrgMember{OrgHandle: "acme",
			UserULID: collabUser(i).ULID, Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
			t.Fatalf("add org member %d: %v", i, err)
		}
	}
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(orgMembers)
	// One private repo, NO collab entries: every member arrives via membership.
	seedPrivateRepoWithWriters(t, srv, "acme", "secret", collabUser(0).ULID, nil)

	if got := len(mustMembers(t, srv, "acme")); got != 10 {
		t.Fatalf("org members counted = %d; want 10 (no collab entries anywhere)", got)
	}
	rec := hydratedRepo(t, srv, "acme", "secret")
	if !srv.collabQuotaExceeded(ctx, rec, collabUser(11).ULID) {
		t.Error("a Pro org at 10 org members must refuse an 11th distinct collaborator")
	}
}

// A public-only org sells no private access, so its members are not counted
// and adding a collaborator to a public repo is never gated.
func TestNamespaceMemberCount_PublicOnlyOrgDoesNotCountOrgMembers(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	all := append([]users.User{alice}, collabUsers(0, 12)...)
	srv, _ := newServerWithUsersAndRepos(t, all, nil)
	enforcePlans(t, srv)
	orgNS := registry.NewOrgNamespaceSQLiteStore(srv.sqlDB)
	orgMembers := registry.NewOrgMemberSQLiteStore(srv.sqlDB)
	if err := orgNS.Add(context.Background(), registry.OrgNamespace{Handle: "acme", CreatedByULID: alice.ULID, CreatedAt: "t"}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	for i := 0; i <= 11; i++ {
		if err := orgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme",
			UserULID: collabUser(i).ULID, Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
			t.Fatalf("add org member %d: %v", i, err)
		}
	}
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(orgMembers)
	if err := srv.repos.Create(context.Background(), registry.Repo{ID: repotest.ID("acme", "docs"), Namespace: "acme", Name: "docs",
		OwnerULID: collabUser(0).ULID, CreatedAt: "t",
		Visibility: registry.VisibilityPublic, DefaultBranch: "main"}); err != nil {
		t.Fatalf("seed public repo: %v", err)
	}
	mustSeedGrants(t, srv, "acme", "docs", "")

	if got := mustCountMembers(t, srv, "acme"); got != 0 {
		t.Fatalf("member count(acme) = %d; want 0 (the org has no private repo)", got)
	}
}
