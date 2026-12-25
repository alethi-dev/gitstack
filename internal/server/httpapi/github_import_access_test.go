package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// accessFixture is a local-mode server whose fake GitHub holds the bare
// repos named in repos ("owner/name"), each optionally with a permission
// file (user_access.go) for everyone's view of it.
type accessFixture struct {
	srv  *Server
	ts   *httptest.Server
	root string
}

func newAccessFixture(t *testing.T, us []users.User, wrap func(githubapp.Provider) githubapp.Provider, repos map[string]string) *accessFixture {
	t.Helper()
	root := t.TempDir()
	for full, perm := range repos {
		upstream := filepath.Join(root, filepath.FromSlash(full)+".git")
		if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
			t.Fatal(err)
		}
		must(t, exec.Command("git", "init", "--bare", "--initial-branch=main", upstream))
		seed := importTestCommit(t, upstream, "seed")
		must(t, exec.Command("git", "--git-dir", upstream, "update-ref", "refs/heads/main", seed))
		if perm != "" {
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(full)+".permission"), []byte(perm), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	srv, ts := newServerWithUsersAndRepos(t, us, nil)
	srv.cfg.GitHubApp.Mode = "local"
	local, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	p := githubapp.Provider(local)
	if wrap != nil {
		p = wrap(local)
	}
	srv.WithGitHubApp(p, githubapp.NewPendingStore(timeNow), nil)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(srv.sqlDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(srv.sqlDB))
	return &accessFixture{srv: srv, ts: ts, root: root}
}

type importRefusal struct {
	status  int
	code    string
	message string
}

func (f *accessFixture) importAs(t *testing.T, token, owner, repo string) importRefusal {
	t.Helper()
	res := doAuthPOST(t, f.ts, "/api/v1/repos/import/github",
		`{"github_owner":"`+owner+`","github_repo":"`+repo+`"}`, token)
	defer res.Body.Close()
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	return importRefusal{status: res.StatusCode, code: body.Error.Code, message: body.Error.Message}
}

// An org member who can only write to a repository on GitHub cannot import
// it: the import would make them its GitStack admin. Nothing is created,
// neither the repo nor the org it would land in. Before the fix the app's
// installation token was the only one asked, and this imported.
func TestGitHubRepoImport_RequiresImporterAdminOnRepo(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{
		"acme/widget":   "write",
		"alice/private": "read",
	})
	for _, full := range []string{"acme/widget", "alice/private"} {
		owner, name, _ := strings.Cut(full, "/")
		got := f.importAs(t, aliceToken, owner, name)
		if got.status != http.StatusForbidden || got.code != "github_repo_admin_required" {
			t.Fatalf("%s: %+v; want 403 github_repo_admin_required", full, got)
		}
		if want := "You need admin access to " + full + " on GitHub to import it."; !strings.HasPrefix(got.message, want) {
			t.Errorf("%s: message %q; want it to start %q", full, got.message, want)
		}
	}
	ctx := context.Background()
	if _, ok := f.srv.repos.Get(ctx, "acme", "widget"); ok {
		t.Error("a writer imported acme/widget")
	}
	if _, ok := f.srv.orgNamespaces.ByHandle(ctx, "acme"); ok {
		t.Error("a refused import created the acme org")
	}
	if _, ok := f.srv.repos.Get(ctx, "alice", "private"); ok {
		t.Error("a reader imported alice/private")
	}
}

// A repository the importer cannot see gets exactly the refusal a missing
// one does, before any size or installation detail: here the server's size
// cap would refuse the hidden repository by name if the access check came
// second. Before the fix the hidden repo answered with its size.
func TestGitHubRepoImport_UnreachableRefusalIsUniform(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{
		"acme/hidden": "none",
		"acme/big":    "",
	})
	f.srv.cfg.Limits.MaxRepoBytes = 1
	hidden := f.importAs(t, aliceToken, "acme", "hidden")
	missing := f.importAs(t, aliceToken, "acme", "missing")
	if hidden.status != http.StatusNotFound || hidden.code != "github_repo_not_found" {
		t.Fatalf("hidden repo: %+v; want 404 github_repo_not_found", hidden)
	}
	if missing.status != hidden.status || missing.code != hidden.code ||
		strings.ReplaceAll(missing.message, "acme/missing", "acme/X") != strings.ReplaceAll(hidden.message, "acme/hidden", "acme/X") {
		t.Fatalf("missing %+v and hidden %+v answer differently", missing, hidden)
	}
	// The cap is live: a repository the caller can see is refused by it.
	if big := f.importAs(t, aliceToken, "acme", "big"); big.code != "repo_too_large" {
		t.Fatalf("visible repo over the cap: %+v; want repo_too_large", big)
	}
}

// A site admin keeps the operator's bypass: their import does not ask
// GitHub what they may do in the repository.
func TestGitHubRepoImport_SiteAdminSkipsAccessCheck(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, []users.User{adminUser()}, nil, map[string]string{"root/tools": "read"})
	if got := f.importAs(t, adminToken, "root", "tools"); got.status != http.StatusOK {
		t.Fatalf("site admin import: %+v; want 200", got)
	}
}

// swappedRepoProvider answers the user-token read with a different
// repository id than the installation read finds, as a rename or a
// delete-and-recreate between the two would.
type swappedRepoProvider struct{ githubapp.Provider }

func (p swappedRepoProvider) UserRepo(ctx context.Context, token, owner, name string) (githubapp.UserRepo, error) {
	r, err := p.Provider.UserRepo(ctx, token, owner, name)
	r.RepoID++
	return r, err
}

func TestGitHubRepoImport_RefusesWhenTheTwoReadsDisagree(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	f := newAccessFixture(t, []users.User{alice}, func(p githubapp.Provider) githubapp.Provider {
		return swappedRepoProvider{p}
	}, map[string]string{"alice/tools": ""})
	if got := f.importAs(t, aliceToken, "alice", "tools"); got.code != "github_repo_not_found" {
		t.Fatalf("mismatched repository ids: %+v; want github_repo_not_found", got)
	}
}

// A plain member of an org on GitHub, importing a repository they
// administer, can't create the org on GitStack by it: its creator becomes
// its owner. The refusal names the fix. Once the org is on GitStack, the
// import still does not make them a member (only an admin of the GitHub org
// joins on import); it goes through once an org owner adds them. Before the
// fix the first importer became the org's owner whatever their GitHub role.
func TestGitHubRepoImport_PlainMemberCannotCreateOrg(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{"acme/widget": ""})
	if err := os.WriteFile(filepath.Join(f.root, "acme", ".org-role"), []byte("member"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.importAs(t, aliceToken, "acme", "widget")
	if got.status != http.StatusForbidden || got.code != "github_org_admin_required" {
		t.Fatalf("plain member's first import: %+v; want 403 github_org_admin_required", got)
	}
	if !strings.Contains(got.message, "Ask an admin of acme to create it on GitStack and add you, then import again.") {
		t.Errorf("message %q does not name the fix", got.message)
	}
	ctx := context.Background()
	if _, ok := f.srv.orgNamespaces.ByHandle(ctx, "acme"); ok {
		t.Fatal("a plain member created the acme org")
	}

	// An admin of acme created it; the member's import still doesn't join
	// it.
	if err := f.srv.orgNamespaces.Add(ctx, registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 1, CreatedByULID: "owner1", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.orgMembers.SeedOwner(ctx, "acme", "owner1", "t"); err != nil {
		t.Fatal(err)
	}
	if got := f.importAs(t, aliceToken, "acme", "widget"); got.status != http.StatusForbidden || got.code != "org_membership_required" {
		t.Fatalf("plain member's import into the existing org: %+v; want 403 org_membership_required", got)
	}
	if _, ok := f.srv.orgMembers.Get(ctx, "acme", alice.ULID); ok {
		t.Fatal("a plain GitHub org member joined acme by importing")
	}

	// An acme owner adds her; the import goes through.
	if err := namespace.AddOrgMember(ctx, f.srv.orgMembers, registry.OrgRoleOwner, "acme", alice.ULID, registry.OrgRoleMember); err != nil {
		t.Fatal(err)
	}
	if got := f.importAs(t, aliceToken, "acme", "widget"); got.status != http.StatusOK {
		t.Fatalf("added member's import into the existing org: %+v; want 200", got)
	}
}

func writeLocalFile(t *testing.T, root, rel, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An existing GitStack org is matched by GitHub id, not login: when the
// login acme now belongs to another GitHub account than the one the org
// was made for, a confirmed member of the new account neither joins the
// org nor imports into it, from their home or from the org's page. Before
// the fix the login alone matched.
func TestGitHubRepoImport_OrgMatchedByGitHubID(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{"acme/widget": ""})
	writeLocalFile(t, f.root, "acme/.github-id", "5")
	ctx := context.Background()
	if err := f.srv.orgNamespaces.Add(ctx, registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", GitHubID: 77, InstallationID: 3, CreatedByULID: "owner1", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.orgMembers.SeedOwner(ctx, "acme", "owner1", "t"); err != nil {
		t.Fatal(err)
	}
	got := f.importAs(t, aliceToken, "acme", "widget")
	if got.status != http.StatusForbidden || got.code != "org_github_mismatch" {
		t.Fatalf("import from home: %+v; want 403 org_github_mismatch", got)
	}
	if _, member := f.srv.orgMembers.Get(ctx, "acme", alice.ULID); member {
		t.Fatal("a member of the new acme joined the old acme org")
	}

	// From the org's page, as one of its managers: still refused.
	manager := alice
	manager.OrgMemberships = map[string]string{"acme": registry.OrgRoleOwner}
	_, err := f.srv.ImportGitHubRepo(ctx, uiserver.GitHubImportRequest{Caller: &manager, Owner: "acme", Repo: "widget", OrgNamespace: "acme"})
	var refusal *uiserver.GitHubRepoError
	if !errors.As(err, &refusal) || refusal.Code != "org_github_mismatch" {
		t.Fatalf("import from the org page: %v; want org_github_mismatch", err)
	}
	if _, ok := f.srv.repos.Get(ctx, "acme", "widget"); ok {
		t.Fatal("acme/widget imported into an org made for another GitHub account")
	}
}

// An org from before GitStack recorded GitHub ids is not joined by login
// alone: a plain member is refused until an admin of the org on GitHub
// links it, which their import does.
func TestGitHubRepoImport_PreIDOrgLinkedByAnAdmin(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{"acme/widget": ""})
	writeLocalFile(t, f.root, "acme/.github-id", "5")
	writeLocalFile(t, f.root, "acme/.org-role", "member")
	ctx := context.Background()
	if err := f.srv.orgNamespaces.Add(ctx, registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 1, CreatedByULID: "owner1", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.orgMembers.SeedOwner(ctx, "acme", "owner1", "t"); err != nil {
		t.Fatal(err)
	}
	if got := f.importAs(t, aliceToken, "acme", "widget"); got.code != "org_github_unlinked" {
		t.Fatalf("plain member into a pre-id org: %+v; want org_github_unlinked", got)
	}
	if org, _ := f.srv.orgNamespaces.ByHandle(ctx, "acme"); org.GitHubID != 0 {
		t.Fatalf("a plain member linked the org to %d", org.GitHubID)
	}
	writeLocalFile(t, f.root, "acme/.org-role", "admin")
	if got := f.importAs(t, aliceToken, "acme", "widget"); got.status != http.StatusOK {
		t.Fatalf("admin into a pre-id org: %+v; want 200", got)
	}
	if org, _ := f.srv.orgNamespaces.ByHandle(ctx, "acme"); org.GitHubID != 5 {
		t.Fatalf("org id = %d after an admin's import; want 5", org.GitHubID)
	}
}

// The first link of a pre-id org must come through the installation the org
// was created with: an admin of whoever holds the login now, reaching it
// through another installation (a deleted and re-registered GitHub org), is
// refused and links nothing.
func TestGitHubRepoImport_PreIDOrgNotLinkedThroughAnotherInstallation(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubInstallations = []int64{1}
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{"acme/widget": ""})
	writeLocalFile(t, f.root, "acme/.github-id", "5")
	writeLocalFile(t, f.root, "acme/.org-role", "admin")
	ctx := context.Background()
	if err := f.srv.orgNamespaces.Add(ctx, registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", InstallationID: 2, CreatedByULID: "owner1", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.orgMembers.SeedOwner(ctx, "acme", "owner1", "t"); err != nil {
		t.Fatal(err)
	}
	if got := f.importAs(t, aliceToken, "acme", "widget"); got.code != "org_github_unlinked" {
		t.Fatalf("admin through another installation into a pre-id org: %+v; want org_github_unlinked", got)
	}
	if org, _ := f.srv.orgNamespaces.ByHandle(ctx, "acme"); org.GitHubID != 0 {
		t.Fatalf("the org was linked to %d through another installation", org.GitHubID)
	}
	if _, member := f.srv.orgMembers.Get(ctx, "acme", alice.ULID); member {
		t.Fatal("alice joined the org")
	}
	if _, ok := f.srv.repos.Get(ctx, "acme", "widget"); ok {
		t.Fatal("acme/widget was imported")
	}
}

// A personal import is matched by the caller's GitHub id: a repository
// whose owner now goes by the caller's old login, but is another account,
// is not imported into the caller's namespace.
func TestGitHubRepoImport_PersonalMatchedByGitHubID(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubID = 7
	f := newAccessFixture(t, []users.User{alice}, nil, map[string]string{"alice/tools": ""})
	writeLocalFile(t, f.root, "alice/.github-id", "8")
	if got := f.importAs(t, aliceToken, "alice", "tools"); got.status == http.StatusOK {
		t.Fatalf("import of another account's repository under alice's old login: %+v; want a refusal", got)
	}
	if _, ok := f.srv.repos.Get(context.Background(), "alice", "tools"); ok {
		t.Fatal("another account's repository was imported into alice's namespace")
	}
	writeLocalFile(t, f.root, "alice/.github-id", "7")
	if got := f.importAs(t, aliceToken, "alice", "tools"); got.status != http.StatusOK {
		t.Fatalf("import of alice's own repository: %+v; want 200", got)
	}
}

// A GitHub repository can be linked to one GitStack repo only, so an
// import of one that is linked already is refused before it is cloned, and
// so is an operator's link of it to a second repo. Before the fix both
// stored a second link, and webhooks went to whichever row came first.
func TestGitHubRepoLinkedToOneRepo(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	f := newAccessFixture(t, []users.User{alice, adminUser()}, nil, map[string]string{"alice/tools": ""})
	ctx := context.Background()
	info, err := f.srv.ghAppProvider.FindRepo(ctx, nil, "alice", "tools")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.srv.repos.Create(ctx, registry.Repo{ID: newRepoID(t), Namespace: "root", Name: "tools-copy", OwnerULID: adminUser().ULID, CreatedAt: "t",
		GitHubLink: registry.GitHubLink{Owner: "alice", Repo: "tools", RepoID: info.RepoID, InstallationID: 1}}); err != nil {
		t.Fatal(err)
	}
	got := f.importAs(t, aliceToken, "alice", "tools")
	if got.status != http.StatusConflict || got.code != "github_repo_linked" {
		t.Fatalf("import of a linked GitHub repository: %+v; want 409 github_repo_linked", got)
	}
	if strings.Contains(got.message, "tools-copy") {
		t.Errorf("refusal %q names the other GitStack repo", got.message)
	}
	if _, ok := f.srv.repos.Get(ctx, "alice", "tools"); ok {
		t.Fatal("a second repo was linked to the GitHub repository")
	}

	if err := f.srv.repos.Create(ctx, registry.Repo{ID: newRepoID(t), Namespace: "root", Name: "other", OwnerULID: adminUser().ULID, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	res := doAuthReq(t, f.ts, http.MethodPut, "/api/v1/admin/repos/root/other/github-link",
		fmt.Sprintf(`{"owner":"alice","repo":"tools","repo_id":%d,"installation_id":1,"mirror_enabled":true}`, info.RepoID), adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("admin link of a linked GitHub repository = %d; want 409", res.StatusCode)
	}
}

func newRepoID(t *testing.T) string {
	t.Helper()
	id, err := registry.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}
