package httpapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// listingProvider is a fake GitHub for the import listing: the user's
// installations and org hints, each installation's repositories, and each
// org's membership answer (nil = member), and repoErr, when set, as every
// installation's repository list answer. Unset methods panic.
type listingProvider struct {
	githubapp.Provider
	insts   []githubapp.UserInstallation
	instErr error
	orgs    []string
	repos   map[int64][]githubapp.InstallationRepo
	repoErr error
	members map[string]error
	// plain names the orgs GitHub confirms a member of without the admin
	// role; every other confirmed org answers admin.
	plain map[string]bool

	mu          sync.Mutex
	memberCalls map[string]int
	repoCalls   int
	repoTokens  []string
}

func (p *listingProvider) ListUserInstallations(context.Context, string) ([]githubapp.UserInstallation, error) {
	return p.insts, p.instErr
}

func (p *listingProvider) ListUserOrgs(context.Context, string) ([]githubapp.UserOrg, error) {
	var out []githubapp.UserOrg
	for _, o := range p.orgs {
		out = append(out, githubapp.UserOrg{Login: o, AvatarURL: "https://avatars.githubusercontent.com/" + o})
	}
	return out, nil
}

func (p *listingProvider) ListInstallationRepos(_ context.Context, token string, id int64) ([]githubapp.InstallationRepo, error) {
	p.mu.Lock()
	p.repoCalls++
	p.repoTokens = append(p.repoTokens, token)
	p.mu.Unlock()
	if p.repoErr != nil {
		return nil, p.repoErr
	}
	repos, ok := p.repos[id]
	if !ok {
		return nil, githubapp.ErrInstallationRequired
	}
	return repos, nil
}

func (p *listingProvider) ConfirmOrgMembership(_ context.Context, _ string, org string) (githubapp.OrgMembership, error) {
	p.mu.Lock()
	if p.memberCalls == nil {
		p.memberCalls = map[string]int{}
	}
	p.memberCalls[org]++
	p.mu.Unlock()
	if err, ok := p.members[org]; ok {
		if err != nil {
			return githubapp.OrgMembership{}, err
		}
		if p.plain[org] {
			return githubapp.OrgMembership{Role: githubapp.OrgRoleMember}, nil
		}
		return githubapp.OrgMembership{Role: githubapp.OrgRoleAdmin}, nil
	}
	return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
}

func orgInstall(id int64, login string) githubapp.UserInstallation {
	return githubapp.UserInstallation{ID: id, Account: login, AccountType: githubapp.AccountTypeOrganization, RepositorySelection: "selected",
		AvatarURL: "https://avatars.githubusercontent.com/" + login, AccountID: 1000 + id}
}

// ghRepo is a repository the caller administers on GitHub.
func ghRepo(owner, name string, id, sizeKB int64) githubapp.InstallationRepo {
	return githubapp.InstallationRepo{Owner: owner, Name: name, RepoID: id, SizeKB: sizeKB, DefaultBranch: "main", Visibility: registry.VisibilityPrivate,
		Permissions: githubapp.RepoPermissions{Admin: true, Push: true, Pull: true}}
}

// listingServer boots a local-mode server (so the user token is always
// usable) with org stores and the given fake GitHub.
func listingServer(t *testing.T, us []users.User, rs []registry.Repo, p *listingProvider) *Server {
	t.Helper()
	srv, _ := newServerWithUsersAndRepos(t, us, rs)
	srv.cfg.GitHubApp.Mode = "local"
	srv.WithGitHubApp(p, githubapp.NewPendingStore(timeNow), nil)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	return srv
}

// addOrg puts the org handle on GitStack, made for the GitHub account
// githubID (0: an org from before GitStack recorded ids).
func addOrg(t *testing.T, srv *Server, handle, ownerULID string, githubID int64) {
	t.Helper()
	addOrgVia(t, srv, handle, ownerULID, githubID, 1)
}

// addOrgVia is addOrg for an org created through installationID.
func addOrgVia(t *testing.T, srv *Server, handle, ownerULID string, githubID, installationID int64) {
	t.Helper()
	if err := srv.orgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: handle, GitHubOwner: handle, GitHubID: githubID, InstallationID: installationID, CreatedByULID: ownerULID, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.orgMembers.SeedOwner(context.Background(), handle, ownerULID, "t"); err != nil {
		t.Fatal(err)
	}
}

func accountByLogin(t *testing.T, l uiserver.GitHubImportListing, login string) uiserver.GitHubImportAccount {
	t.Helper()
	for _, a := range l.Accounts {
		if a.Login == login {
			return a
		}
	}
	t.Fatalf("no account %q in %+v", login, l.Accounts)
	return uiserver.GitHubImportAccount{}
}

func repoByName(t *testing.T, a uiserver.GitHubImportAccount, name string) uiserver.GitHubImportRepo {
	t.Helper()
	for _, r := range a.Repos {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no repo %q under %s", name, a.Login)
	return uiserver.GitHubImportRepo{}
}

// Every account state on the import page's org board, from one listing.
func TestGitHubImportListing_AccountStates(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	carol := eveUser()
	dave := eveUser()
	dave.Handle = "dave"
	p := &listingProvider{
		insts: []githubapp.UserInstallation{
			{ID: 1, Account: "alice", AccountType: "User", RepositorySelection: "all", AvatarURL: "https://avatars.githubusercontent.com/u/1"},
			orgInstall(2, "alethi-dev"),
			orgInstall(3, "northwind"),
			orgInstall(4, "woodgrove"),
			orgInstall(5, "tailspin"),
			orgInstall(6, "litware"),
			orgInstall(7, "settings"),
			orgInstall(8, "adatum"),
			orgInstall(9, "bob"),
			{ID: 10, Account: "someone", AccountType: "User"},
			orgInstall(11, "suspended"),
			orgInstall(12, "noperm"),
			orgInstall(13, "joiner"),
			orgInstall(14, "contoso"),
			orgInstall(15, "renamed"),
			orgInstall(16, "legacy"),
			orgInstall(17, "relinked"),
			orgInstall(18, "reinstalled"),
			orgInstall(19, "adminjoin"),
		},
		orgs: []string{"alethi-dev", "fabrikam"},
		repos: map[int64][]githubapp.InstallationRepo{
			1:  {ghRepo("alice", "dotfiles", 101, 12)},
			2:  {ghRepo("alethi-dev", "infra", 201, 31)},
			3:  {ghRepo("northwind", "web", 301, 120)},
			4:  {ghRepo("woodgrove", "x", 401, 1)},
			5:  {ghRepo("tailspin", "x", 501, 1)},
			6:  {ghRepo("litware", "x", 601, 1)},
			7:  {ghRepo("settings", "x", 701, 1)},
			8:  {ghRepo("adatum", "x", 801, 1)},
			9:  {ghRepo("bob", "x", 901, 1)},
			10: {ghRepo("someone", "x", 1001, 1)},
			12: {ghRepo("noperm", "x", 1201, 1)},
			13: {ghRepo("joiner", "x", 1301, 1)},
			14: {ghRepo("contoso", "x", 1401, 1)},
			15: {ghRepo("renamed", "x", 1501, 1)},
			16: {ghRepo("legacy", "x", 1601, 1)},
			17: {ghRepo("relinked", "x", 1701, 1)},
			18: {ghRepo("reinstalled", "x", 1801, 1)},
			19: {ghRepo("adminjoin", "x", 1901, 1)},
		},
		// contoso: a plain member, and not on GitStack yet. joiner: a plain
		// member of an org that is, so an org owner must add her.
		// adminjoin: an admin of an org that is, so she joins on import.
		plain: map[string]bool{"contoso": true, "joiner": true, "legacy": true},
		members: map[string]error{
			"alethi-dev": nil, "northwind": nil, "woodgrove": nil, "tailspin": nil,
			"settings": nil, "bob": nil, "suspended": nil, "joiner": nil, "contoso": nil,
			"renamed": nil, "legacy": nil, "relinked": nil, "reinstalled": nil, "adminjoin": nil,
			"litware": githubapp.ErrNotOrgMember,
			"adatum":  &githubapp.OrgSSORequiredError{Org: "adatum", URL: "https://github.com/orgs/adatum/sso?authorization_request=x"},
			"noperm":  githubapp.ErrOrgMembershipUnverifiable,
		},
	}
	srv := listingServer(t, []users.User{alice, bob, carol, dave}, nil, p)
	enforcePlans(t, srv)
	// alethi-dev: alice is an owner. woodgrove: an owner removed her.
	// tailspin: at Free's three seats. joiner: on GitStack, but she is a
	// plain member of the GitHub org. adminjoin: on GitStack, she joins on
	// import as an admin of the GitHub org.
	addOrg(t, srv, "alethi-dev", alice.ULID, 1002)
	addOrg(t, srv, "woodgrove", bob.ULID, 1004)
	if err := namespace.AddOrgMember(context.Background(), srv.orgMembers, registry.OrgRoleOwner, "woodgrove", alice.ULID, registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	if err := namespace.RemoveOrgMember(context.Background(), srv.orgMembers, registry.OrgRoleOwner, "woodgrove", alice.ULID); err != nil {
		t.Fatal(err)
	}
	addOrg(t, srv, "tailspin", bob.ULID, 1005)
	for _, u := range []string{carol.ULID, dave.ULID} {
		if err := namespace.AddOrgMember(context.Background(), srv.orgMembers, registry.OrgRoleOwner, "tailspin", u, registry.OrgRoleMember); err != nil {
			t.Fatal(err)
		}
	}
	addOrg(t, srv, "joiner", bob.ULID, 1013)
	addOrg(t, srv, "adminjoin", bob.ULID, 1019)
	// renamed: the GitStack org was made for another GitHub account, which
	// held the login before. legacy: from before ids, and alice is a plain
	// member. relinked: from before ids, and alice is an admin through the
	// installation it was created with, so her view links it. reinstalled:
	// from before ids, alice is an admin, but through another installation
	// than the one it was created with, so nothing links it.
	addOrg(t, srv, "renamed", bob.ULID, 77)
	addOrg(t, srv, "legacy", bob.ULID, 0)
	addOrgVia(t, srv, "relinked", bob.ULID, 0, 17)
	addOrgVia(t, srv, "reinstalled", bob.ULID, 0, 1)

	got, err := srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice})
	if err != nil {
		t.Fatal(err)
	}
	if got.Reconnect {
		t.Fatal("listing asks to reconnect; the local token is always usable")
	}
	for _, tc := range []struct {
		login string
		state uiserver.GitHubImportAccountState
		check func(a uiserver.GitHubImportAccount)
	}{
		{"alice", uiserver.ImportAccountReady, func(a uiserver.GitHubImportAccount) {
			if a.Org || a.Namespace != "alice" || !a.AllRepos || len(a.Repos) != 1 || a.AvatarURL != "https://avatars.githubusercontent.com/u/1" {
				t.Errorf("personal: %+v", a)
			}
		}},
		{"alethi-dev", uiserver.ImportAccountReady, func(a uiserver.GitHubImportAccount) {
			if !a.Org || a.NewOrg || a.Role != registry.OrgRoleOwner || a.Namespace != "alethi-dev" {
				t.Errorf("existing org: %+v", a)
			}
		}},
		{"northwind", uiserver.ImportAccountReady, func(a uiserver.GitHubImportAccount) {
			if !a.NewOrg || a.Namespace != "northwind" || a.Plan.Tier != "free" || a.Plan.MaxRepos != plans.For(plans.TierFree).MaxRepos {
				t.Errorf("new org: %+v", a)
			}
		}},
		{"joiner", uiserver.ImportAccountNotMemberHere, nil},
		{"adminjoin", uiserver.ImportAccountReady, func(a uiserver.GitHubImportAccount) {
			if a.NewOrg || a.Role != "" {
				t.Errorf("joins on import: %+v", a)
			}
		}},
		{"woodgrove", uiserver.ImportAccountNotMemberHere, nil},
		{"renamed", uiserver.ImportAccountNameUnavailable, func(a uiserver.GitHubImportAccount) {
			if a.Detail != "other_github" || len(a.Repos) != 0 {
				t.Errorf("org made for another GitHub account: %+v", a)
			}
		}},
		{"legacy", uiserver.ImportAccountNameUnavailable, func(a uiserver.GitHubImportAccount) {
			if a.Detail != "unlinked" {
				t.Errorf("pre-id org, plain member: %+v", a)
			}
		}},
		{"relinked", uiserver.ImportAccountReady, nil},
		{"reinstalled", uiserver.ImportAccountNameUnavailable, func(a uiserver.GitHubImportAccount) {
			if a.Detail != "unlinked" {
				t.Errorf("pre-id org, admin through another installation: %+v", a)
			}
		}},
		{"contoso", uiserver.ImportAccountNeedsOrgAdmin, func(a uiserver.GitHubImportAccount) {
			if len(a.Repos) != 0 || a.NewOrg {
				t.Errorf("a plain member is offered a new org's repositories: %+v", a)
			}
		}},
		{"tailspin", uiserver.ImportAccountNoSeat, func(a uiserver.GitHubImportAccount) {
			if a.Plan.MaxMembers != 3 || a.Plan.Members != 3 || len(a.Repos) != 0 {
				t.Errorf("no seat: %+v", a)
			}
		}},
		{"litware", uiserver.ImportAccountOutsideCollaborator, nil},
		{"settings", uiserver.ImportAccountNameUnavailable, func(a uiserver.GitHubImportAccount) {
			if a.Detail != "reserved" {
				t.Errorf("reserved name detail = %q", a.Detail)
			}
		}},
		{"bob", uiserver.ImportAccountNameUnavailable, func(a uiserver.GitHubImportAccount) {
			if a.Detail != "taken" {
				t.Errorf("user-handle collision detail = %q", a.Detail)
			}
		}},
		{"adatum", uiserver.ImportAccountSSORequired, func(a uiserver.GitHubImportAccount) {
			if a.ActionURL != "https://github.com/orgs/adatum/sso?authorization_request=x" {
				t.Errorf("SSO action = %q", a.ActionURL)
			}
		}},
		{"someone", uiserver.ImportAccountOtherUser, nil},
		{"suspended", uiserver.ImportAccountUnavailable, nil},
		{"noperm", uiserver.ImportAccountUnverified, nil},
		{"fabrikam", uiserver.ImportAccountAppNotInstalled, func(a uiserver.GitHubImportAccount) {
			if a.ActionURL == "" || a.InstallationID != 0 || a.AvatarURL != "https://avatars.githubusercontent.com/fabrikam" {
				t.Errorf("app not installed: %+v", a)
			}
		}},
	} {
		a := accountByLogin(t, got, tc.login)
		if a.State != tc.state {
			t.Errorf("%s: state = %q; want %q", tc.login, a.State, tc.state)
			continue
		}
		if tc.check != nil {
			tc.check(a)
		}
		if tc.state != uiserver.ImportAccountReady && len(a.Repos) != 0 {
			t.Errorf("%s: a %s account lists repositories", tc.login, tc.state)
		}
	}
	if got.Accounts[0].Login != "alice" {
		t.Errorf("first account = %s; want the personal one", got.Accounts[0].Login)
	}
	// An existing org with no avatar on record gets GitHub's, once.
	if org, _ := srv.orgNamespaces.ByHandle(context.Background(), "alethi-dev"); org.AvatarURL != "https://avatars.githubusercontent.com/alethi-dev" || org.GitHubID != 1002 {
		t.Errorf("alethi-dev org = %+v; want its GitHub avatar and id filled in", org)
	}
	// A pre-id org is linked to GitHub's account only by an admin's view.
	if org, _ := srv.orgNamespaces.ByHandle(context.Background(), "relinked"); org.GitHubID != 1017 {
		t.Errorf("relinked org id = %d; want 1017 from an admin's view", org.GitHubID)
	}
	if org, _ := srv.orgNamespaces.ByHandle(context.Background(), "legacy"); org.GitHubID != 0 {
		t.Errorf("legacy org id = %d; a plain member's view must not link it", org.GitHubID)
	}
	if org, _ := srv.orgNamespaces.ByHandle(context.Background(), "reinstalled"); org.GitHubID != 0 {
		t.Errorf("reinstalled org id = %d; a view through another installation must not link it", org.GitHubID)
	}
	if listed, _ := srv.users.ByULID(context.Background(), alice.ULID); len(listed.GitHubInstallations) != len(p.insts) {
		t.Errorf("stored installations = %v; want GitHub's %d", listed.GitHubInstallations, len(p.insts))
	}
}

// Membership is asked once per org, however many repositories it has and
// however many times the page lists it inside the cache window; Refresh
// asks again.
func TestGitHubImportListing_MembershipOncePerOrg(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	p := &listingProvider{
		insts: []githubapp.UserInstallation{orgInstall(2, "acme")},
		repos: map[int64][]githubapp.InstallationRepo{2: {
			ghRepo("acme", "a", 1, 1), ghRepo("acme", "b", 2, 1), ghRepo("acme", "c", 3, 1),
		}},
		members: map[string]error{"acme": nil},
	}
	srv := listingServer(t, []users.User{alice}, nil, p)
	ctx := context.Background()
	for range 2 {
		if _, err := srv.GitHubImportListing(ctx, uiserver.GitHubImportListingRequest{Caller: &alice}); err != nil {
			t.Fatal(err)
		}
	}
	if n := p.memberCalls["acme"]; n != 1 {
		t.Fatalf("membership asked %d times across two cached listings; want 1", n)
	}
	if p.repoCalls != 1 {
		t.Fatalf("repositories listed %d times; want 1", p.repoCalls)
	}
	if _, err := srv.GitHubImportListing(ctx, uiserver.GitHubImportListingRequest{Caller: &alice, Refresh: true}); err != nil {
		t.Fatal(err)
	}
	if n := p.memberCalls["acme"]; n != 2 {
		t.Fatalf("membership asked %d times after a refresh; want 2", n)
	}
}

// Each repository carries what the preflight needs: blocked when already
// imported, its name is taken in the destination, or GitHub's reported size
// is over the per-repository cap; and the plan usage of the destination.
func TestGitHubImportListing_RepoPreflight(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	existing := []registry.Repo{
		{Namespace: "alice", Name: "gitstack", OwnerULID: alice.ULID, CreatedAt: "t",
			GitHubLink: registry.GitHubLink{Owner: "alice", Repo: "gitstack", RepoID: 11, InstallationID: 1}},
		{Namespace: "alice", Name: "api", OwnerULID: alice.ULID, CreatedAt: "t"},
	}
	for i := range existing {
		id, err := registry.NewID()
		if err != nil {
			t.Fatal(err)
		}
		existing[i].ID = id
	}
	now := time.Now()
	recent := ghRepo("alice", "dotfiles", 10, 12)
	recent.PushedAt = now
	p := &listingProvider{
		insts: []githubapp.UserInstallation{{ID: 1, Account: "alice", AccountType: "User"}},
		repos: map[int64][]githubapp.InstallationRepo{1: {
			ghRepo("alice", "gitstack", 11, 200),
			ghRepo("alice", "api", 12, 80),
			ghRepo("alice", "photos", 13, 600*1024),
			recent,
		}},
	}
	srv := listingServer(t, []users.User{alice}, existing, p)
	enforcePlans(t, srv)
	got, err := srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice})
	if err != nil {
		t.Fatal(err)
	}
	a := accountByLogin(t, got, "alice")
	if r := repoByName(t, a, "gitstack"); r.Blocked != uiserver.ImportRepoImported || r.ImportedAs != "alice/gitstack" {
		t.Errorf("linked repo: %+v", r)
	}
	if r := repoByName(t, a, "api"); r.Blocked != uiserver.ImportRepoNameTaken {
		t.Errorf("taken name: %+v", r)
	}
	if r := repoByName(t, a, "photos"); r.Blocked != uiserver.ImportRepoTooLarge || r.SizeBytes != 600*1024*1024 {
		t.Errorf("600 MiB on Free (500 MiB per repo): %+v", r)
	}
	if r := repoByName(t, a, "dotfiles"); r.Blocked != "" {
		t.Errorf("importable repo blocked: %+v", r)
	}
	if a.Repos[0].Name != "dotfiles" {
		t.Errorf("first repo = %s; want the most recently pushed", a.Repos[0].Name)
	}
	if a.Plan.MaxRepos != plans.For(plans.TierFree).MaxRepos || a.Plan.Repos != 2 || a.Plan.PoolBytes != 1<<30 || a.Plan.RepoCapBytes != 500<<20 || !a.Plan.RepoCapIsPlan {
		t.Errorf("plan = %+v; want Free's repo ceiling (2 used), 1 GiB pool, 500 MiB per repo", a.Plan)
	}
}

// A sign-in GitHub refuses, or a stored token that no longer decrypts, asks
// for one reconnect instead of listing anything.
func TestGitHubImportListing_Reconnect(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	p := &listingProvider{instErr: githubapp.ErrUserAuthorizationRequired}
	srv := listingServer(t, []users.User{alice}, nil, p)
	got, err := srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice})
	if err != nil || !got.Reconnect || len(got.Accounts) != 0 {
		t.Fatalf("revoked sign-in: listing = %+v, %v; want reconnect", got, err)
	}

	// The user view reads fine (or comes from the cache), but the user-token
	// repository list is refused: still one reconnect, not an Unavailable row.
	pr := &listingProvider{
		insts:   []githubapp.UserInstallation{orgInstall(1, "acme")},
		repoErr: githubapp.ErrUserAuthorizationRequired,
	}
	srvRepos := listingServer(t, []users.User{alice}, nil, pr)
	got, err = srvRepos.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice})
	if err != nil || !got.Reconnect || len(got.Accounts) != 0 {
		t.Fatalf("revoked sign-in on the repository list: listing = %+v, %v; want reconnect", got, err)
	}

	// github mode reads the stored token: none at all, then one that does
	// not decrypt.
	srv.cfg.GitHubApp.Mode = "github"
	got, err = srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice, Refresh: true})
	if err != nil || !got.Reconnect {
		t.Fatalf("no token: listing = %+v, %v; want reconnect", got, err)
	}
	stored, _ := srv.users.ByULID(context.Background(), alice.ULID)
	if err := srv.users.SetGitHubAppTokens(context.Background(), alice.ULID, users.GitHubAppTokens{
		AccessToken: "not-a-sealed-secret", AccessTokenExpiresAt: stored.GitHubAppAccessTokenExpiresAt,
		RefreshToken: stored.GitHubAppRefreshToken, RefreshTokenExpiresAt: stored.GitHubAppRefreshTokenExpiresAt,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice, Refresh: true})
	if err != nil || !got.Reconnect {
		t.Fatalf("undecryptable token: listing = %+v, %v; want reconnect", got, err)
	}
}

// The repository list is GitHub's answer to the caller's own token, and a
// repository GitHub says they can see but do not administer is offered
// blocked: importing it would make them its admin here. A site admin, whose
// import skips the check, gets it unblocked. Before the fix every
// repository of the installation was offered.
func TestGitHubImportListing_MarksReposWithoutAdmin(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	root := adminUser()
	writeOnly := ghRepo("acme", "docs", 21, 10)
	writeOnly.Permissions = githubapp.RepoPermissions{Push: true, Pull: true}
	p := &listingProvider{
		insts:   []githubapp.UserInstallation{orgInstall(1, "acme")},
		repos:   map[int64][]githubapp.InstallationRepo{1: {ghRepo("acme", "web", 20, 10), writeOnly}},
		members: map[string]error{"acme": nil},
	}
	srv := listingServer(t, []users.User{alice, root}, nil, p)
	got, err := srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &alice})
	if err != nil {
		t.Fatal(err)
	}
	a := accountByLogin(t, got, "acme")
	if r := repoByName(t, a, "docs"); r.Blocked != uiserver.ImportRepoNotAdmin {
		t.Errorf("write-only repo: %+v; want blocked not_admin", r)
	}
	if r := repoByName(t, a, "web"); r.Blocked != "" {
		t.Errorf("admin repo blocked: %+v", r)
	}
	if len(p.repoTokens) == 0 || p.repoTokens[0] != "local" {
		t.Errorf("repositories listed with %q; want the user's own token", p.repoTokens)
	}
	got, err = srv.GitHubImportListing(context.Background(), uiserver.GitHubImportListingRequest{Caller: &root})
	if err != nil {
		t.Fatal(err)
	}
	if r := repoByName(t, accountByLogin(t, got, "acme"), "docs"); r.Blocked != "" {
		t.Errorf("site admin sees the write-only repo blocked: %+v", r)
	}
}
