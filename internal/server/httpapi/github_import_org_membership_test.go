package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// membershipProvider is the local provider with GitHub's org membership
// answer replaced: member confirms an admin of the org, plain a plain
// member, neither no membership.
type membershipProvider struct {
	githubapp.Provider
	member bool
	plain  bool
}

func (p membershipProvider) ConfirmOrgMembership(context.Context, string, string) (githubapp.OrgMembership, error) {
	switch {
	case p.member:
		return githubapp.OrgMembership{Role: githubapp.OrgRoleAdmin}, nil
	case p.plain:
		return githubapp.OrgMembership{Role: githubapp.OrgRoleMember}, nil
	}
	return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
}

// orgImportFromHome boots a local-mode server where alice holds installation
// 1 (the one the local provider resolves acme/widget through) and imports
// acme/widget from her own home, which routes the import into the acme org
// namespace. It returns the server and the response.
func orgImportFromHome(t *testing.T, member bool, setup func(srv *Server, alice users.User)) (*Server, *http.Response) {
	t.Helper()
	return orgImportFromHomeAs(t, membershipProvider{member: member}, setup)
}

// orgImportFromHomeAs is orgImportFromHome with GitHub's membership answer
// given in full (answer's Provider is filled in with the local provider).
func orgImportFromHomeAs(t *testing.T, answer membershipProvider, setup func(srv *Server, alice users.User)) (*Server, *http.Response) {
	t.Helper()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "acme", "widget.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=trunk", upstream))
	seed := importTestCommit(t, upstream, "seed")
	must(t, exec.Command("git", "--git-dir", upstream, "update-ref", "refs/heads/trunk", seed))
	must(t, exec.Command("git", "--git-dir", upstream, "symbolic-ref", "HEAD", "refs/heads/trunk"))

	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.cfg.GitHubApp.Mode = "local"
	local, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: upstreamRoot})
	if err != nil {
		t.Fatal(err)
	}
	answer.Provider = local
	srv.WithGitHubApp(answer, githubapp.NewPendingStore(timeNow), nil)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	if setup != nil {
		setup(srv, alice)
	}
	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"acme","github_repo":"widget"}`, aliceToken)
	t.Cleanup(func() { res.Body.Close() })
	return srv, res
}

func errorCode(t *testing.T, res *http.Response) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	return body.Error.Code
}

// An outside collaborator holds acme's installation (GitHub lists it to them)
// but is not an acme member. Importing must not create the acme namespace
// with them as its owner.
func TestGitHubRepoImport_OrgImportRequiresConfirmedMembership(t *testing.T) {
	t.Parallel()
	srv, res := orgImportFromHome(t, false, nil)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", res.StatusCode)
	}
	if code := errorCode(t, res); code != "github_owner_mismatch" {
		t.Fatalf("error = %q; want github_owner_mismatch", code)
	}
	if _, ok := srv.orgNamespaces.ByHandle(context.Background(), "acme"); ok {
		t.Fatal("an outside collaborator created the acme org namespace")
	}
	if _, ok := srv.repos.Get(context.Background(), "acme", "widget"); ok {
		t.Fatal("repo imported for an outside collaborator")
	}
}

// A confirmed GitHub member whom an acme owner removed stays out: the import
// neither re-adds them nor lands a repo in an org they do not belong to.
func TestGitHubRepoImport_OrgImportRespectsRemoval(t *testing.T) {
	t.Parallel()
	srv, res := orgImportFromHome(t, true, func(srv *Server, alice users.User) {
		if err := srv.orgNamespaces.Add(context.Background(), registry.OrgNamespace{
			Handle: "acme", GitHubOwner: "acme", InstallationID: 1, CreatedByULID: "owner1", CreatedAt: "t",
		}); err != nil {
			t.Fatal(err)
		}
		if err := srv.orgMembers.SeedOwner(context.Background(), "acme", "owner1", "t"); err != nil {
			t.Fatal(err)
		}
		if err := namespace.AddOrgMember(context.Background(), srv.orgMembers, registry.OrgRoleOwner, "acme", alice.ULID, registry.OrgRoleMember); err != nil {
			t.Fatal(err)
		}
		if err := namespace.RemoveOrgMember(context.Background(), srv.orgMembers, registry.OrgRoleOwner, "acme", alice.ULID); err != nil {
			t.Fatal(err)
		}
	})
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", res.StatusCode)
	}
	if code := errorCode(t, res); code != "org_membership_required" {
		t.Fatalf("error = %q; want org_membership_required", code)
	}
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	if _, ok := srv.orgMembers.Get(context.Background(), "acme", alice.ULID); ok {
		t.Fatal("the import re-added a removed member")
	}
	if _, ok := srv.repos.Get(context.Background(), "acme", "widget"); ok {
		t.Fatal("a removed member imported into the org")
	}
}

// A confirmed member importing from a new org creates it as its owner.
func TestGitHubRepoImport_OrgImportByConfirmedMember(t *testing.T) {
	t.Parallel()
	srv, res := orgImportFromHome(t, true, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d (%s); want 200", res.StatusCode, errorCode(t, res))
	}
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	m, ok := srv.orgMembers.Get(context.Background(), "acme", alice.ULID)
	if !ok || m.Role != registry.OrgRoleOwner {
		t.Fatalf("acme membership = %+v, %v; want owner", m, ok)
	}
	if _, ok := srv.repos.Get(context.Background(), "acme", "widget"); !ok {
		t.Fatal("repo not imported into acme")
	}
}

// addAcmeOrg puts the acme org on GitStack, owned by owner1, before an
// import from it.
func addAcmeOrg(t *testing.T, srv *Server) {
	t.Helper()
	if err := srv.orgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 1, CreatedByULID: "owner1", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.orgMembers.SeedOwner(context.Background(), "acme", "owner1", "t"); err != nil {
		t.Fatal(err)
	}
}

// A plain member of the GitHub org does not join its GitStack org by
// importing: a GitStack org member writes to every org repo, which the
// GitHub org may not let them do. An org owner adds them instead.
func TestGitHubRepoImport_OrgImportPlainMemberNotJoined(t *testing.T) {
	t.Parallel()
	srv, res := orgImportFromHomeAs(t, membershipProvider{plain: true}, func(srv *Server, _ users.User) { addAcmeOrg(t, srv) })
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", res.StatusCode)
	}
	if code := errorCode(t, res); code != "org_membership_required" {
		t.Fatalf("error = %q; want org_membership_required", code)
	}
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	if _, ok := srv.orgMembers.Get(context.Background(), "acme", alice.ULID); ok {
		t.Fatal("a plain GitHub org member joined acme by importing")
	}
	if _, ok := srv.repos.Get(context.Background(), "acme", "widget"); ok {
		t.Fatal("a plain GitHub org member imported into acme")
	}
}

// An admin of the GitHub org still joins its GitStack org, as a member,
// when they import one of its repos.
func TestGitHubRepoImport_OrgImportAdminJoinsExistingOrg(t *testing.T) {
	t.Parallel()
	srv, res := orgImportFromHome(t, true, func(srv *Server, _ users.User) { addAcmeOrg(t, srv) })
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d (%s); want 200", res.StatusCode, errorCode(t, res))
	}
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	if m, ok := srv.orgMembers.Get(context.Background(), "acme", alice.ULID); !ok || m.Role != registry.OrgRoleMember {
		t.Fatalf("acme membership = %+v, %v; want member", m, ok)
	}
	if _, ok := srv.repos.Get(context.Background(), "acme", "widget"); !ok {
		t.Fatal("repo not imported into acme")
	}
}
