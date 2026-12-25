package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// rosterProvider is GitHub as the org membership paths read it: the app's
// installations by id (installs), each GitHub org's member lists by login
// (rosters; any other login answers as GitHub does for an org it cannot
// find), and each user token's own membership answer (answers), which only
// the adding paths ask.
type rosterProvider struct {
	*redirectInstallProvider
	t        *testing.T
	installs map[int64]installAnswer
	rosters  map[string]githubapp.OrgRoster
	answers  map[string]orgAnswer
	// asked counts ConfirmOrgMembership calls by user token; rosterCalls
	// counts OrgRoster calls by org login.
	asked       map[string]int
	rosterCalls map[string]int
}

type installAnswer struct {
	inst githubapp.OrgInstallation
	err  error
}

// orgAnswer is a user token's membership answer: for org alone when org
// is set (any other org is not theirs), else for every org asked about.
type orgAnswer struct {
	m   githubapp.OrgMembership
	err error
	org string
}

func (p *rosterProvider) ConfirmOrgMembership(_ context.Context, token, org string) (githubapp.OrgMembership, error) {
	p.asked[token]++
	a, ok := p.answers[token]
	if !ok || (a.org != "" && !strings.EqualFold(a.org, org)) {
		return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
	}
	return a.m, a.err
}

func (p *rosterProvider) OrgInstallation(_ context.Context, id int64) (githubapp.OrgInstallation, error) {
	a, ok := p.installs[id]
	if !ok {
		return githubapp.OrgInstallation{}, githubapp.ErrInstallationRequired
	}
	return a.inst, a.err
}

func (p *rosterProvider) OrgRoster(_ context.Context, _ int64, login string) (githubapp.OrgRoster, error) {
	p.rosterCalls[login]++
	r, ok := p.rosters[login]
	if !ok {
		return githubapp.OrgRoster{}, fmt.Errorf("GET /orgs/%s/members: status 404", login)
	}
	return r, nil
}

func (p *rosterProvider) RefreshUserToken(context.Context, string) (githubapp.UserToken, error) {
	p.t.Error("refreshed a user's GitHub token")
	return githubapp.UserToken{AccessToken: "refreshed"}, nil
}

// orgRemovalFixture is a server with the "acme" org (GitHub id 100, made
// with installation 42, which GitHub reports on account 100 as "acme") and
// helpers that add users and set the GitHub org's roster.
type orgRemovalFixture struct {
	s        *Server
	us       users.Store
	oms      registry.OrgMemberStore
	ons      registry.OrgNamespaceStore
	provider *rosterProvider
	// githubIDs is each GitHub account's id, by handle.
	githubIDs map[string]int64
}

func newOrgRemovalFixture(t *testing.T) *orgRemovalFixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	f := &orgRemovalFixture{
		us:  users.NewPostgresStore(sqlDB),
		ons: registry.NewOrgNamespacePostgresStore(sqlDB),
		oms: registry.NewOrgMemberPostgresStore(sqlDB),
		provider: &rosterProvider{
			redirectInstallProvider: &redirectInstallProvider{}, t: t,
			installs: map[int64]installAnswer{42: {inst: githubapp.OrgInstallation{AccountID: 100, Login: "acme"}}},
			rosters:  map[string]githubapp.OrgRoster{},
			answers:  map[string]orgAnswer{}, asked: map[string]int{}, rosterCalls: map[string]int{},
		},
		githubIDs: map[string]int64{},
	}
	if err := f.ons.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", GitHubID: 100, InstallationID: 42, CreatedByULID: "someone",
	}); err != nil {
		t.Fatal(err)
	}
	f.s = &Server{users: f.us, orgNamespaces: f.ons, orgMembers: f.oms, ghAppProvider: f.provider,
		token: "test-token", sqlDB: sqlDB}
	return f
}

// githubID is handle's GitHub account id, made up the first time.
func (f *orgRemovalFixture) githubID(handle string) int64 {
	if id, ok := f.githubIDs[handle]; ok {
		return id
	}
	f.githubIDs[handle] = int64(500 + len(f.githubIDs))
	return f.githubIDs[handle]
}

// user adds handle, holding the GitHub account of the same name and
// installations 42 and 77, with a stored GitHub token "tok-<handle>" (none
// when withToken is false) that GitHub answers with a.
func (f *orgRemovalFixture) user(t *testing.T, handle string, withToken bool, a orgAnswer) string {
	t.Helper()
	uid, _ := ulid.New()
	u := users.User{ULID: uid, Handle: handle, GitHubID: f.githubID(handle), GitHubLogin: handle,
		GitHubInstallations: []int64{42, 77}}
	if withToken {
		sealed, err := githubapp.SealSecret("test-token", "tok-"+handle)
		if err != nil {
			t.Fatal(err)
		}
		u.GitHubAppAccessToken = sealed
	}
	if err := f.us.Add(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	f.provider.answers["tok-"+handle] = a
	return uid
}

// setRoster gives the GitHub org login these member lists, by handle:
// admins, plain (members but not admins) and public (shown publicly).
func (f *orgRemovalFixture) setRoster(login string, admins, plain, public []string) {
	r := githubapp.OrgRoster{Admins: map[int64]bool{}, Members: map[int64]bool{}, Public: map[int64]bool{}}
	for _, h := range admins {
		r.Admins[f.githubID(h)] = true
		r.Members[f.githubID(h)] = true
	}
	for _, h := range plain {
		r.Members[f.githubID(h)] = true
	}
	for _, h := range public {
		r.Public[f.githubID(h)] = true
	}
	f.provider.rosters[login] = r
}

// githubMember makes userULID an acme member the way the GitHub sync does.
func (f *orgRemovalFixture) githubMember(t *testing.T, userULID string) {
	t.Helper()
	if err := namespace.SyncOrgMember(context.Background(), f.oms, "acme", userULID, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *orgRemovalFixture) isMember(userULID string) bool {
	_, ok := f.oms.Get(context.Background(), "acme", userULID)
	return ok
}

// removals is the github_remove audit rows written so far.
func (f *orgRemovalFixture) removals(t *testing.T) []string {
	t.Helper()
	return auditArgsFor(t, f.s, "org.member.github_remove")
}

var (
	answerAdmin     = orgAnswer{m: githubapp.OrgMembership{Role: githubapp.OrgRoleAdmin, OrgID: 100}}
	answerPlain     = orgAnswer{m: githubapp.OrgMembership{Role: githubapp.OrgRoleMember, OrgID: 100}}
	answerNotMember = orgAnswer{err: githubapp.ErrNotOrgMember}
)

// The sweep reads the GitHub org's roster through the installation and
// judges every member GitHub added by GitHub id: one missing from it goes,
// as does a plain member; an admin stays. A member added by hand, and a
// GitStack user with no GitHub account on record, stay whatever the roster
// says. No user's own token is used.
func TestGitHubOrgMemberSweep(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	ctx := context.Background()

	leaver := f.user(t, "leaver", true, answerNotMember)
	demoted := f.user(t, "demoted", true, answerPlain)
	admin := f.user(t, "admin", true, answerAdmin)
	notoken := f.user(t, "notoken", false, answerNotMember)
	manual := f.user(t, "manual", true, answerNotMember)
	unlinked, _ := ulid.New()
	if err := f.us.Add(ctx, users.User{ULID: unlinked, Handle: "unlinked"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{leaver, demoted, admin, notoken, unlinked} {
		f.githubMember(t, u)
	}
	if err := namespace.AddOrgMember(ctx, f.oms, registry.OrgRoleOwner, "acme", manual, registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	f.setRoster("acme", []string{"admin"}, []string{"demoted"}, nil)

	f.s.githubOrgMemberSweepOnce(ctx)

	for name, u := range map[string]string{"leaver": leaver, "demoted": demoted, "notoken": notoken} {
		if f.isMember(u) {
			t.Errorf("%s is still an acme member", name)
		}
	}
	for name, u := range map[string]string{"admin": admin, "manual": manual, "unlinked": unlinked} {
		if !f.isMember(u) {
			t.Errorf("the sweep removed %s", name)
		}
	}
	if n := len(f.provider.asked); n != 0 {
		t.Errorf("the sweep asked GitHub with %d users' own tokens", n)
	}
	got := f.removals(t)
	if len(got) != 3 {
		t.Fatalf("audit rows = %v; want one per removal (3)", got)
	}
	reasons := strings.Join(got, " ")
	if strings.Count(reasons, `"not_member"`) != 2 || strings.Count(reasons, `"not_admin"`) != 1 {
		t.Fatalf("audit rows = %v; want 2 not_member and 1 not_admin", got)
	}

	// A second pass finds nothing more to remove and audits nothing.
	f.s.githubOrgMemberSweepOnce(ctx)
	if got := f.removals(t); len(got) != 3 {
		t.Fatalf("after a second pass, audit rows = %v; want still 3", got)
	}
}

// A renamed GitHub org is followed through its installation: the sweep
// reads the roster under the new login, keeps its admins, and records the
// new login. The old login now answers with another org's roster, which
// would remove alice.
func TestGitHubOrgMemberSweep_RenamedOrgKeepsAdmins(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	ctx := context.Background()
	alice := f.user(t, "alice", true, orgAnswer{m: answerAdmin.m, org: "acme-inc"})
	f.githubMember(t, alice)
	f.provider.installs[42] = installAnswer{inst: githubapp.OrgInstallation{AccountID: 100, Login: "acme-inc"}}
	f.setRoster("acme-inc", []string{"alice"}, nil, nil)
	f.setRoster("acme", []string{"boss"}, nil, nil)

	f.s.githubOrgMemberSweepOnce(ctx)

	if !f.isMember(alice) {
		t.Fatal("the sweep removed alice, an admin of the renamed org")
	}
	if n := f.provider.rosterCalls["acme"]; n != 0 {
		t.Fatalf("roster reads = %v; want none of the old login acme", f.provider.rosterCalls)
	}
	if org, _ := f.ons.ByHandle(ctx, "acme"); org.GitHubOwner != "acme-inc" {
		t.Fatalf("acme's GitHub login = %q; want acme-inc", org.GitHubOwner)
	}
	if got := f.removals(t); len(got) != 0 {
		t.Fatalf("audit rows = %v; want none", got)
	}
}

// Signing in as an admin of a renamed org keeps the membership the same
// call adds: the org just confirmed is not re-checked, and a re-check
// would ask by the installation anyway, never by the old login.
func TestSyncConfirmedOrgMemberships_RenamedOrgAdminStays(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, orgAnswer{m: answerAdmin.m, org: "acme-inc"})
	f.provider.installs[42] = installAnswer{inst: githubapp.OrgInstallation{AccountID: 100, Login: "acme-inc"}}
	f.setRoster("acme-inc", []string{"alice"}, nil, nil)

	f.s.syncConfirmedOrgMemberships(context.Background(), alice, "tok-alice", []githubapp.UserInstallation{
		{ID: 42, Account: "acme-inc", AccountType: githubapp.AccountTypeOrganization, AccountID: 100},
	})
	if !f.isMember(alice) {
		t.Fatal("alice is an admin of the renamed org but is not an acme member")
	}
	if got := f.removals(t); len(got) != 0 {
		t.Fatalf("audit rows = %v; want none", got)
	}
}

// The org the same sign-in just confirmed alice an admin of is not
// re-checked, so a roster GitHub has not updated yet cannot take the
// membership away.
func TestSyncConfirmedOrgMemberships_JustConfirmedAdminSkipsRecheck(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerAdmin)
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"boss"}, nil, nil)

	f.s.syncConfirmedOrgMemberships(context.Background(), alice, "tok-alice", []githubapp.UserInstallation{
		{ID: 42, Account: "acme", AccountType: githubapp.AccountTypeOrganization, AccountID: 100},
	})
	if !f.isMember(alice) {
		t.Fatal("alice was just confirmed an acme admin but lost her membership to a lagging roster")
	}
	if got := f.removals(t); len(got) != 0 {
		t.Fatalf("audit rows = %v; want none", got)
	}
	if n := f.provider.rosterCalls["acme"]; n != 0 {
		t.Fatalf("roster reads = %v; want none of acme", f.provider.rosterCalls)
	}
}

// Signing in again re-checks the user's GitHub-added memberships through
// each org's installation, including orgs whose installation the user no
// longer sees: an org they left on GitHub drops them here.
func TestSyncConfirmedOrgMemberships_RemovesLeftOrg(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"boss"}, nil, nil)

	f.s.syncConfirmedOrgMemberships(context.Background(), alice, "tok-alice", nil)
	if f.isMember(alice) {
		t.Fatal("alice left acme on GitHub but is still a member")
	}
}

// An import GitHub answers with a plain membership drops the GitHub
// membership the importer had once the org's roster agrees, and the import
// is refused as for any non-member.
func TestImportOrgNamespace_RemovesDemotedGitHubMember(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerPlain)
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"boss"}, []string{"alice"}, nil)
	caller, _ := f.us.ByULID(context.Background(), alice)

	_, refusal := f.s.importOrgNamespace(context.Background(), caller, githubapp.RepoInfo{
		Owner: "acme", OwnerID: 100, Name: "widgets", InstallationID: 42,
	})
	if refusal == nil || refusal.Code != "org_membership_required" {
		t.Fatalf("refusal = %+v; want org_membership_required", refusal)
	}
	if f.isMember(alice) {
		t.Fatal("alice is a plain member on GitHub but kept her GitHub-added membership")
	}
}

// A new GitHub org that took over the old org's login cannot remove anyone
// from the old one: an import from it is judged against the old org's own
// installation, where the caller is still an admin. The old login now
// answers with another org's roster, which would remove alice.
func TestImportOrgNamespace_ReclaimedLoginKeepsOldOrgMember(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	f.githubMember(t, alice)
	f.provider.installs[42] = installAnswer{inst: githubapp.OrgInstallation{AccountID: 100, Login: "acme-old"}}
	f.setRoster("acme-old", []string{"alice"}, nil, nil)
	f.setRoster("acme", []string{"boss"}, nil, nil)
	caller, _ := f.us.ByULID(context.Background(), alice)

	_, refusal := f.s.importOrgNamespace(context.Background(), caller, githubapp.RepoInfo{
		Owner: "acme", OwnerID: 200, Name: "widgets", InstallationID: 77,
	})
	if refusal == nil {
		t.Fatal("the import from another GitHub org went through")
	}
	if !f.isMember(alice) {
		t.Fatal("an import from the org that took acme's login removed alice from the old acme")
	}
	if n := f.provider.rosterCalls["acme"]; n != 0 {
		t.Fatalf("roster reads = %v; want none of the old login acme", f.provider.rosterCalls)
	}
}

// sweepKeepsEveryone runs the sweep over acme, where GitHub would remove
// alice if the roster could be trusted, and requires that it removed and
// audited no one.
func sweepKeepsEveryone(t *testing.T, f *orgRemovalFixture, alice string) {
	t.Helper()
	f.s.githubOrgMemberSweepOnce(context.Background())
	if !f.isMember(alice) {
		t.Fatal("the sweep removed alice")
	}
	if got := f.removals(t); len(got) != 0 {
		t.Fatalf("audit rows = %v; want none", got)
	}
}

// An org whose installation the app no longer has is unknown: everyone
// stays.
func TestGitHubOrgMemberSweep_KeepsAllWhenInstallationGone(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"boss"}, nil, nil)
	f.provider.installs[42] = installAnswer{err: githubapp.ErrInstallationRequired}
	sweepKeepsEveryone(t, f, alice)
}

// A suspended installation is unknown too.
func TestGitHubOrgMemberSweep_KeepsAllWhenSuspended(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"boss"}, nil, nil)
	f.provider.installs[42] = installAnswer{inst: githubapp.OrgInstallation{AccountID: 100, Login: "acme", Suspended: true}}
	sweepKeepsEveryone(t, f, alice)
}

// An installation on another GitHub account than the org's is not the
// org's, so its roster says nothing about the org's members.
func TestGitHubOrgMemberSweep_KeepsAllOnAccountMismatch(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"boss"}, nil, nil)
	f.provider.installs[42] = installAnswer{inst: githubapp.OrgInstallation{AccountID: 999, Login: "acme"}}
	sweepKeepsEveryone(t, f, alice)
}

// The sweep never refreshes a user's GitHub token, even an expired one: it
// reads the roster with the installation's token.
func TestGitHubOrgMemberSweep_NeverRefreshesUserTokens(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	ctx := context.Background()
	alice := f.user(t, "alice", true, answerAdmin)
	u, _ := f.us.ByULID(ctx, alice)
	refresh, err := githubapp.SealSecret("test-token", "refresh-alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.us.SetGitHubAppTokens(ctx, alice, users.GitHubAppTokens{
		AccessToken: u.GitHubAppAccessToken, AccessTokenExpiresAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
		RefreshToken: refresh, RefreshTokenExpiresAt: time.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	f.githubMember(t, alice)
	f.setRoster("acme", []string{"alice"}, nil, nil)

	f.s.githubOrgMemberSweepOnce(ctx)
	if !f.isMember(alice) {
		t.Fatal("the sweep removed alice, an admin")
	}
	if f.provider.rosterCalls["acme"] != 1 {
		t.Fatalf("roster reads = %v; want one of acme", f.provider.rosterCalls)
	}
}

// An installation that cannot see concealed members lists only the public
// ones under role=all too, so absence from it proves nothing: the absent
// member stays. A listed plain member is still removed as not an admin.
func TestGitHubOrgMemberSweep_ConcealedNotVisibleKeepsAbsent(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	carol := f.user(t, "carol", true, answerPlain)
	f.githubMember(t, alice)
	f.githubMember(t, carol)
	f.setRoster("acme", []string{"boss"}, []string{"carol"}, []string{"boss", "carol"})

	f.s.githubOrgMemberSweepOnce(context.Background())
	if !f.isMember(alice) {
		t.Fatal("alice is absent from a roster that shows only public members, and was removed")
	}
	if f.isMember(carol) {
		t.Fatal("carol is listed as a plain member but kept her membership")
	}
	if got := f.removals(t); len(got) != 1 || !strings.Contains(got[0], `"not_admin"`) {
		t.Fatalf("audit rows = %v; want one not_admin", got)
	}
}

// Every GitHub org has an owner, so a roster with no admin is one the
// installation cannot read: everyone stays.
func TestGitHubOrgMemberSweep_EmptyAdminsKeepsAll(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerNotMember)
	carol := f.user(t, "carol", true, answerPlain)
	f.githubMember(t, alice)
	f.githubMember(t, carol)
	f.setRoster("acme", nil, []string{"carol"}, nil)

	sweepKeepsEveryone(t, f, alice)
	if !f.isMember(carol) {
		t.Fatal("the sweep removed carol on a roster with no admins")
	}
}

// The sweep reads each org's roster once, however many of its members
// GitHub added.
func TestGitHubOrgMemberSweep_OneRosterPerOrg(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	alice := f.user(t, "alice", true, answerAdmin)
	bob := f.user(t, "bob", true, answerAdmin)
	f.githubMember(t, alice)
	f.githubMember(t, bob)
	f.setRoster("acme", []string{"alice", "bob"}, nil, nil)

	f.s.githubOrgMemberSweepOnce(context.Background())
	if n := f.provider.rosterCalls["acme"]; n != 1 {
		t.Fatalf("roster reads of acme = %d; want 1", n)
	}
	if !f.isMember(alice) || !f.isMember(bob) {
		t.Fatal("the sweep removed an admin")
	}
}

// orgEvent is an organization webhook body about handle in the GitHub org
// with id orgID.
func (f *orgRemovalFixture) orgEvent(action, handle, role string, orgID int64) []byte {
	return []byte(fmt.Sprintf(`{"action":%q,"membership":{"state":"active","role":%q,"user":{"login":%q,"id":%d}},
	  "organization":{"login":"acme","id":%d},"installation":{"id":42}}`, action, role, handle, f.githubIDs[handle], orgID))
}

// GitHub's organization webhook removes a member GitHub added once GitHub
// says they left the org, and leaves everyone else alone.
func TestGitHubOrgMemberWebhook(t *testing.T) {
	t.Parallel()
	f := newOrgRemovalFixture(t)
	ctx := context.Background()
	maya := f.user(t, "maya", true, answerAdmin)
	carol := f.user(t, "carol", true, answerAdmin)
	maya2 := f.user(t, "maya2", true, answerAdmin)
	dave := f.user(t, "dave", true, answerAdmin)
	elsewhere := f.user(t, "elsewhere", true, answerAdmin)
	manual := f.user(t, "manual", true, answerAdmin)
	for _, u := range []string{maya, carol, maya2, dave, elsewhere} {
		f.githubMember(t, u)
	}
	if err := namespace.AddOrgMember(ctx, f.oms, registry.OrgRoleOwner, "acme", manual, registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	recv := f.s.newWebhookReceiver()
	deliver := func(body []byte) {
		t.Helper()
		if status, err := recv.Process(ctx, "organization", body); err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
	}

	deliver(f.orgEvent("member_removed", "maya", "admin", 100))
	deliver(f.orgEvent("member_removed", "maya", "admin", 100)) // a redelivery
	deliver(f.orgEvent("member_added", "carol", "member", 100))
	deliver(f.orgEvent("member_added", "maya2", "", 100))
	deliver(f.orgEvent("member_added", "dave", "admin", 100))
	deliver(f.orgEvent("member_removed", "elsewhere", "member", 999))
	deliver(f.orgEvent("member_removed", "manual", "member", 100))
	deliver(f.orgEvent("member_removed", "nobody-here", "member", 100))

	if f.isMember(maya) {
		t.Errorf("maya is still an acme member")
	}
	for name, u := range map[string]string{"carol": carol, "maya2": maya2, "dave": dave, "elsewhere": elsewhere, "manual": manual} {
		if !f.isMember(u) {
			t.Errorf("the webhook removed %s", name)
		}
	}
	got := auditArgsFor(t, f.s, "org.member.github_remove")
	if len(got) != 1 || !strings.Contains(got[0], "webhook") {
		t.Fatalf("audit rows = %v; want 1 removal via the webhook", got)
	}
	if n := len(f.provider.asked); n != 0 {
		t.Fatalf("the webhook asked GitHub %d times; it should trust the signed delivery", n)
	}
}
