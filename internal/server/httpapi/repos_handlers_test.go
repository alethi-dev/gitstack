package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestRepoCreateOwnerOnly(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser(), bobUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("alice/site: %d", res.StatusCode)
	}
	res = doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"x"}`, bobToken)
	if res.StatusCode != 403 {
		t.Fatalf("bob into alice: %d", res.StatusCode)
	}
}

// TestRepoCreateBlockedAtRepoCap proves the repo-count hard gate fires through
// handleRepoCreate: with enforcement on and a free namespace already at its
// repo ceiling, creating one more is 402 plan_required.
func TestRepoCreateBlockedAtRepoCap(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	freeCap := plans.For(plans.TierFree).MaxRepos
	seeded := make([]registry.Repo, 0, freeCap)
	for i := range freeCap {
		seeded = append(seeded, registry.Repo{ID: repotest.ID("alice", fmt.Sprintf("r%d", i)), Namespace: "alice", Name: fmt.Sprintf("r%d", i),
			OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate})
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, seeded)
	enforcePlans(t, srv)

	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"oneMore"}`, aliceToken)
	if res.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d; want 402", res.StatusCode)
	}
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body.Error.Code != "plan_required" {
		t.Errorf("code = %q; want plan_required", body.Error.Code)
	}
}

func TestRepoCreateAdminCanCreateAnywhere(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"y"}`, adminToken)
	if res.StatusCode != 200 {
		t.Fatalf("admin into alice: %d", res.StatusCode)
	}
}

func TestRepoCreateUnknownNamespace(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"ghost","name":"x"}`, aliceToken)
	if res.StatusCode != 400 {
		t.Fatalf("unknown ns: %d", res.StatusCode)
	}
}

// wireOrgNamespace wires org namespace `handle` onto srv with the given
// users as plain members, sharing srv.sqlDB so the auth middleware's
// per-request membership load sees the rows.
func wireOrgNamespace(t *testing.T, srv *Server, handle string, memberULIDs ...string) {
	t.Helper()
	orgNS := registry.NewOrgNamespacePostgresStore(srv.sqlDB)
	orgMembers := registry.NewOrgMemberPostgresStore(srv.sqlDB)
	if err := orgNS.Add(context.Background(), registry.OrgNamespace{Handle: handle, GitHubOwner: handle, CreatedAt: "t"}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	for _, u := range memberULIDs {
		if err := orgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: handle,
			UserULID: u, Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
			t.Fatalf("add org member: %v", err)
		}
	}
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(orgMembers)
}

// A plain (non-admin) org member creates a repo directly in the org
// namespace; the row is org-owned with the creating member's ULID, same as
// the GitHub import path.
func TestRepoCreateOrgMember(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"acme","name":"site"}`, aliceToken)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("member create into acme: %d: %s", res.StatusCode, body)
	}
	got, ok := srv.repos.Get(context.Background(), "acme", "site")
	if !ok {
		t.Fatal("acme/site missing from registry")
	}
	if got.Namespace != "acme" {
		t.Errorf("Namespace = %q; want acme", got.Namespace)
	}
	if got.OwnerULID != alice.ULID {
		t.Errorf("OwnerULID = %q; want creating member %q", got.OwnerULID, alice.ULID)
	}
}

func TestRepoCreateOrgNonMemberForbidden(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"acme","name":"x"}`, bobToken)
	if res.StatusCode != 403 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("non-member into acme: %d: %s", res.StatusCode, body)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "not a member of the namespace") {
		t.Errorf("body should say the caller is not a member; got: %s", body)
	}
}

// Site admins bypass org membership, mirroring the user-namespace bypass.
func TestRepoCreateOrgAdminBypassesMembership(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), alice}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"acme","name":"y"}`, adminToken)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("admin into acme: %d: %s", res.StatusCode, body)
	}
}

// A namespace that is neither a user nor a wired org stays 400
// unknown_namespace even with org stores present.
func TestRepoCreateUnknownNamespaceWithOrgsWired(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"ghost","name":"x"}`, aliceToken)
	if res.StatusCode != 400 {
		t.Fatalf("unknown ns with orgs wired: %d", res.StatusCode)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "unknown_namespace") {
		t.Errorf("body missing code=unknown_namespace; got: %s", body)
	}
}

// A server without WithOrgNamespaces (the store is nil) refuses an org-looking
// namespace with the same clean 400, not a panic.
func TestRepoCreateOrgNamespaceWithoutOrgStore(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"acme","name":"x"}`, aliceToken)
	if res.StatusCode != 400 {
		t.Fatalf("org ns without org store: %d", res.StatusCode)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "unknown_namespace") {
		t.Errorf("body missing code=unknown_namespace; got: %s", body)
	}
}

// A server wired with only the org-namespace store (no org-member store) is
// treated as having no org support: the clean 400 unknown_namespace, not a
// 403, mirroring TestRepoCreateOrgNamespaceWithoutOrgStore.
func TestRepoCreateOrgNamespacesWithoutMembersStore(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	orgNS := registry.NewOrgNamespacePostgresStore(srv.sqlDB)
	if err := orgNS.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedAt: "t"}); err != nil {
		t.Fatalf("add org: %v", err)
	}
	srv.WithOrgNamespaces(orgNS)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"acme","name":"x"}`, aliceToken)
	if res.StatusCode != 400 {
		t.Fatalf("org ns without members store: %d", res.StatusCode)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "unknown_namespace") {
		t.Errorf("body missing code=unknown_namespace; got: %s", body)
	}
}

// The --github create variant goes through the same owner validation: an org
// member can create a GitHub-linked repo in the org namespace.
func TestGitHubRepoCreateOrgMember(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: ghRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}

	res := doAuthPOST(t, ts, "/api/v1/repos/create/github",
		`{"namespace":"acme","name":"site","github_owner":"acme"}`, aliceToken)
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("member github-create into acme: %d: %s", res.StatusCode, body)
	}
	got, ok := srv.repos.Get(context.Background(), "acme", "site")
	if !ok {
		t.Fatal("acme/site missing from registry")
	}
	if got.OwnerULID != alice.ULID {
		t.Errorf("OwnerULID = %q; want creating member %q", got.OwnerULID, alice.ULID)
	}
	if got.GitHubLink.Owner != "acme" || got.GitHubLink.Repo != "site" {
		t.Errorf("GitHubLink = %+v; want acme/site", got.GitHubLink)
	}
}

// With github_owner omitted from the request, an org-namespace create
// defaults the GitHub mirror to the org row's GitHubOwner, not the caller's
// personal login or handle.
func TestGitHubRepoCreateOrgMemberDefaultsOrgOwner(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: ghRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}

	res := doAuthPOST(t, ts, "/api/v1/repos/create/github",
		`{"namespace":"acme","name":"site2"}`, aliceToken)
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("member github-create into acme without github_owner: %d: %s", res.StatusCode, body)
	}
	got, ok := srv.repos.Get(context.Background(), "acme", "site2")
	if !ok {
		t.Fatal("acme/site2 missing from registry")
	}
	if got.GitHubLink.Owner != "acme" {
		t.Errorf("GitHubLink.Owner = %q; want org default acme", got.GitHubLink.Owner)
	}
}

func TestRepoCreateDuplicate(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	_, ts := newServerWithUsersAndRepos(t, []users.User{alice},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site"}`, aliceToken)
	if res.StatusCode != 409 {
		t.Fatalf("dup: %d", res.StatusCode)
	}
}

func TestRepoListFiltersByReadability(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	eve := eveUser()
	_, ts := newServerWithUsersAndRepos(t, []users.User{alice, eve},
		[]registry.Repo{{ID: repotest.ID("alice", "private"), Namespace: "alice", Name: "private", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	res := doAuthGET(t, ts, "/api/v1/repos", eveToken)
	defer res.Body.Close()
	var out []map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if len(out) != 0 {
		t.Errorf("eve should see no repos; got %+v", out)
	}
	res = doAuthGET(t, ts, "/api/v1/repos", aliceToken)
	defer res.Body.Close()
	out = nil
	_ = json.NewDecoder(res.Body).Decode(&out)
	if len(out) != 1 {
		t.Fatalf("alice should see 1 repo; got %+v", out)
	}
	owner, _ := out[0]["owner"].(map[string]any)
	if owner == nil {
		t.Fatalf("owner missing from list item: %+v", out[0])
	}
	if owner["ulid"] != alice.ULID {
		t.Errorf("owner.ulid = %v, want %s", owner["ulid"], alice.ULID)
	}
	if owner["handle"] != alice.Handle {
		t.Errorf("owner.handle = %v, want %s", owner["handle"], alice.Handle)
	}
}

func TestRepoGetReturnsCollaborators(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	mustSeedGrants(t, srv, "alice", "site", "writers = [\""+bob.ULID+"\"]\n")
	res := doAuthGET(t, ts, "/api/v1/repos/alice/site", aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	collabs, _ := out["collaborators"].([]any)
	if len(collabs) != 1 {
		t.Errorf("collabs = %+v", collabs)
	}
}

func TestRepoDeleteRequiresAdminOrOwner(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	// Create the on-disk bare repo so delete's RemoveAll has something to do;
	// bob's write grant (not enough to delete) lives in the owners file.
	mustSeedGrants(t, srv, "alice", "site", "writers = [\""+bob.ULID+"\"]\n")
	// bob (write-collab) tries to delete: 403
	req, _ := http.NewRequest("DELETE", ts.URL+"/api/v1/repos/alice/site", nil)
	req.Header.Set("Authorization", "Bearer "+bobToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 403 {
		t.Errorf("bob delete = %d", res.StatusCode)
	}
	// owner can delete
	req, _ = http.NewRequest("DELETE", ts.URL+"/api/v1/repos/alice/site", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Errorf("owner delete = %d", res.StatusCode)
	}
}

func TestRepoCreate_RejectsReservedNamespace(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{adminUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"login","name":"foo"}`, adminToken)
	if res.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d, want 400; body=%s", res.StatusCode, body)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), `"invalid_namespace"`) {
		t.Errorf("body missing code=invalid_namespace; got: %s", body)
	}
}

func TestRepoCreateWithPublicVisibility(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos",
		`{"namespace":"alice","name":"site","visibility":"public"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	got, ok := srv.repos.Get(context.Background(), "alice", "site")
	if !ok {
		t.Fatalf("repo not in store after create")
	}
	if got.Visibility != registry.VisibilityPublic {
		t.Errorf("Visibility = %q; want public", got.Visibility)
	}
}

func TestGitHubRepoImportLocalProvider(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "alice", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=trunk", upstream))
	seed := importTestCommit(t, upstream, "seed")
	must(t, exec.Command("git", "--git-dir", upstream, "update-ref", "refs/heads/trunk", seed))
	must(t, exec.Command("git", "--git-dir", upstream, "symbolic-ref", "HEAD", "refs/heads/trunk"))
	// Refs a writer on the source could have pushed ahead of the import. A
	// review meta ref among them would otherwise be read as a live review
	// once the mirror clone is served; only heads and tags may
	// survive the import.
	for _, ref := range []string{
		"refs/gitstack/reviews/R1/meta", "refs/pull/1/head", "refs/remotes/origin/trunk", "refs/tags/v1",
	} {
		must(t, exec.Command("git", "--git-dir", upstream, "update-ref", ref, seed))
	}

	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	got, ok := srv.repos.Get(context.Background(), "alice", "upstream")
	if !ok {
		t.Fatal("imported repo missing from registry")
	}
	if got.DefaultBranch != "trunk" {
		t.Errorf("DefaultBranch = %q; want trunk", got.DefaultBranch)
	}
	if got.Visibility != registry.VisibilityPrivate {
		t.Errorf("Visibility = %q; want private", got.Visibility)
	}
	if got.GitHubLink.Owner != "alice" || got.GitHubLink.Repo != "upstream" || !got.GitHubLink.MirrorEnabled {
		t.Errorf("GitHubLink = %+v", got.GitHubLink)
	}
	freshAlice, ok := srv.users.ByULID(context.Background(), alice.ULID)
	if !ok {
		t.Fatal("alice missing after import")
	}
	if !containsInt64(freshAlice.GitHubInstallations, got.GitHubLink.InstallationID) {
		t.Errorf("GitHubInstallations = %v; want %d", freshAlice.GitHubInstallations, got.GitHubLink.InstallationID)
	}
	bare := registeredBare(t, srv, "alice", "upstream")
	importedTip := strings.TrimSpace(importTestGit(t, bare, "rev-parse", "refs/heads/trunk"))
	if importedTip != seed {
		t.Errorf("imported tip = %s; want %s", importedTip, seed)
	}
	gotRefs := strings.TrimSpace(importTestGit(t, bare, "for-each-ref", "--format=%(refname)"))
	if want := "refs/heads/trunk\nrefs/tags/v1"; gotRefs != want {
		t.Errorf("imported refs = %q; want %q (foreign refs must not survive import)", gotRefs, want)
	}
	list := doAuthGET(t, ts, "/api/v1/repos", aliceToken)
	defer list.Body.Close()
	var rows []map[string]any
	if err := json.NewDecoder(list.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("repo list rows = %+v; want 1", rows)
	}
	if rows[0]["default_branch"] != "trunk" || rows[0]["main_sha"] != seed {
		t.Errorf("repo list row = %+v; want default_branch=trunk main_sha=%s", rows[0], seed)
	}
}

func TestGitHubRepoImportNotFoundAndRejectsOverrides(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	// Org-owned repo: the upfront owner-match gate is gone; access now falls
	// through to the caller's own access check, which returns 404 (repo not
	// in local fixture).
	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"dev","github_repo":"upstream"}`, aliceToken)
	if res.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("org owner missing repo: want 404, got %d: %s", res.StatusCode, body)
	}
	res.Body.Close()

	res = doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream","name":"renamed"}`, aliceToken)
	if res.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("name override status %d: %s", res.StatusCode, body)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "unsupported_import_override") {
		t.Errorf("body missing code=unsupported_import_override; got: %s", body)
	}

	res = doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream","visibility":"public"}`, aliceToken)
	if res.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("visibility override status %d: %s", res.StatusCode, body)
	}
	body, _ = io.ReadAll(res.Body)
	if !strings.Contains(string(body), "unsupported_import_override") {
		t.Errorf("body missing code=unsupported_import_override; got: %s", body)
	}
}

// TestGitHubRepoImport_ReservedOrgLoginRejected verifies that importing a
// repo from a GitHub org whose login is a GitStack-reserved route segment
// (GitHub happily allows orgs named "settings") fails with a 400
// invalid_namespace, not a 500.
func TestGitHubRepoImport_ReservedOrgLoginRejected(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "settings", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=main", upstream))
	seed := importTestCommit(t, upstream, "seed")
	must(t, exec.Command("git", "--git-dir", upstream, "update-ref", "refs/heads/main", seed))

	// Admin caller: bypasses the org-membership gate so the request reaches
	// EnsureOrg, where namespace validation rejects the reserved login.
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser()}, nil)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	orgDB := dbtest.Open(t)
	srv.WithOrgNamespaces(registry.NewOrgNamespacePostgresStore(orgDB))
	srv.WithOrgMembers(registry.NewOrgMemberPostgresStore(orgDB))

	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"settings","github_repo":"upstream"}`, adminToken)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), `"invalid_namespace"`) {
		t.Errorf("body missing code=invalid_namespace; got: %s", body)
	}
	if !strings.Contains(string(body), "settings") {
		t.Errorf("error message should name the org login; got: %s", body)
	}
}

func TestRepoCreateDefaultsVisibilityToPrivate(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos",
		`{"namespace":"alice","name":"site"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	got, _ := srv.repos.Get(context.Background(), "alice", "site")
	if got.Visibility != registry.VisibilityPrivate {
		t.Errorf("Visibility = %q; want private", got.Visibility)
	}
}

func TestRepoCreateRejectsInvalidVisibility(t *testing.T) {
	t.Parallel()
	_, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos",
		`{"namespace":"alice","name":"site","visibility":"weird"}`, aliceToken)
	if res.StatusCode != 400 {
		t.Fatalf("status %d; want 400", res.StatusCode)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "invalid_visibility") {
		t.Errorf("error code missing from body: %s", body)
	}
}

// TestRepoSetVisibility flips a repo's visibility as a site admin and as the
// owner. Each PATCH answers with the new visibility, stores it, and a
// following GET reports it.
func TestRepoSetVisibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		from, to registry.Visibility
		token    string
	}{
		{"admin private to public", registry.VisibilityPrivate, registry.VisibilityPublic, adminToken},
		{"admin public to private", registry.VisibilityPublic, registry.VisibilityPrivate, adminToken},
		{"owner private to public", registry.VisibilityPrivate, registry.VisibilityPublic, aliceToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alice := aliceUser()
			srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), alice},
				[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
					CreatedAt: "t", Visibility: tc.from}})
			// A private flip drops the repo's lanes, which reads the repo.
			if err := repotest.Create(srv.cfg.RepoRoot, "alice", "site"); err != nil {
				t.Fatal(err)
			}
			res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site",
				`{"visibility":"`+string(tc.to)+`"}`, tc.token)
			if res.StatusCode != 200 {
				t.Fatalf("PATCH status %d", res.StatusCode)
			}
			if got := readJSON(t, res)["visibility"]; got != string(tc.to) {
				t.Errorf("PATCH body visibility = %v; want %s", got, tc.to)
			}
			if got, _ := srv.repos.Get(context.Background(), "alice", "site"); got.Visibility != tc.to {
				t.Errorf("stored visibility = %q; want %s", got.Visibility, tc.to)
			}
			get := doAuthGET(t, ts, "/api/v1/repos/alice/site", tc.token)
			if get.StatusCode != 200 {
				t.Fatalf("GET status %d", get.StatusCode)
			}
			if got := readJSON(t, get)["visibility"]; got != string(tc.to) {
				t.Errorf("GET visibility = %v; want %s", got, tc.to)
			}
		})
	}
}

// TestRepoSetVisibilityRejected covers the malformed and impossible requests:
// each is refused with its own code and leaves the stored visibility alone.
// Anonymous and stranger callers are the existence-oracle probes in
// repo_existence_oracle_test.go.
func TestRepoSetVisibilityRejected(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), alice},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	for _, tc := range []struct {
		name   string
		repo   string
		body   string
		status int
		code   string
	}{
		{"invalid value", "site", `{"visibility":"weird"}`, 400, "invalid_visibility"},
		{"malformed JSON", "site", `not-json{`, 400, "bad_request"},
		{"missing field", "site", `{}`, 400, "missing_visibility"},
		{"unknown field", "site", `{"visibilty":"public"}`, 400, "bad_request"},
		{"unknown repo", "ghost", `{"visibility":"public"}`, 404, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := doAuthPATCH(t, ts, "/api/v1/repos/alice/"+tc.repo, tc.body, adminToken)
			if res.StatusCode != tc.status {
				t.Fatalf("status %d; want %d", res.StatusCode, tc.status)
			}
			if tc.code != "" {
				if code := errCode(t, res); code != tc.code {
					t.Errorf("code %q; want %s", code, tc.code)
				}
			}
			if got, _ := srv.repos.Get(context.Background(), "alice", "site"); got.Visibility != registry.VisibilityPrivate {
				t.Errorf("stored visibility = %q; want private (unchanged)", got.Visibility)
			}
		})
	}
}

// enforcePlans flips a test server into plan-enforcing mode with a wired
// (empty → all-free) plan store, so the SKU gates fire.
func enforcePlans(t *testing.T, srv *Server) {
	t.Helper()
	srv.cfg.Plans.Enforce = true
	// Share the server's DB so the plan store and the resolver can resolve a
	// namespace to its owning user (and back to a plan). A separate DB would
	// have no users. The resolver reads the plan as production's does.
	srv.plans = plans.New(srv.sqlDB)
	srv.resolver = billing.NewResolver(billing.NewStore(srv.sqlDB), true)
}

func TestRepoSetVisibilityPublicToPrivateBlockedOverFreeCap(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	// Public repo with owner + 3 collaborators = 4 distinct users, over free's
	// 3. The grants live in the owners file, whose principals must resolve to
	// real users to count.
	u2 := users.User{ULID: "01J000000000000000000000A2", Handle: "u2", CreatedAt: "t"}
	u3 := users.User{ULID: "01J000000000000000000000A3", Handle: "u3", CreatedAt: "t"}
	u4 := users.User{ULID: "01J000000000000000000000A4", Handle: "u4", CreatedAt: "t"}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, u2, u3, u4},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPublic}})
	mustSeedGrants(t, srv, "alice", "site", "writers = [\"u2\", \"u3\", \"u4\"]\n")
	enforcePlans(t, srv)

	res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"visibility":"private"}`, aliceToken)
	if res.StatusCode != 402 {
		t.Fatalf("status %d; want 402", res.StatusCode)
	}
	if got, _ := srv.repos.Get(context.Background(), "alice", "site"); got.Visibility != registry.VisibilityPublic {
		t.Errorf("repo should remain public after a blocked flip, got %q", got.Visibility)
	}
}

func TestRepoSetVisibilityPublicToPrivateAllowedAtFreeCap(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	// Public repo with owner + 2 collaborators = 3 distinct users, exactly free's cap.
	u2 := users.User{ULID: "01J000000000000000000000A2", Handle: "u2", CreatedAt: "t"}
	u3 := users.User{ULID: "01J000000000000000000000A3", Handle: "u3", CreatedAt: "t"}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, u2, u3},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPublic}})
	mustSeedGrants(t, srv, "alice", "site", "writers = [\"u2\", \"u3\"]\n")
	enforcePlans(t, srv)

	res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"visibility":"private"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("status %d; want 200 (3 users fits the free cap)", res.StatusCode)
	}
	if got, _ := srv.repos.Get(context.Background(), "alice", "site"); got.Visibility != registry.VisibilityPrivate {
		t.Errorf("repo should be private, got %q", got.Visibility)
	}
}

func importTestCommit(t *testing.T, bare, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(importTestGit(t, bare, "mktree"))
	cmd := exec.Command("git", "--git-dir", bare, "commit-tree", tree, "-m", msg)
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit-tree: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func importTestGit(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"--git-dir", bare}, args...)
	cmd := exec.Command("git", cmdArgs...)
	if len(args) == 1 && args[0] == "mktree" {
		cmd.Stdin = strings.NewReader("")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", cmdArgs, err, out)
	}
	return string(out)
}

// TestRepoSetVisibilityResponseBuiltFromRec asserts the PATCH response carries
// the requested visibility plus the rec fields from the auth-loaded record,
// without a second store read. This protects against the TOCTOU re-read regressing.
func TestRepoSetVisibilityResponseBuiltFromRec(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), alice, bob},
		[]registry.Repo{{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
			CreatedAt: "2026-01-01T00:00:00Z", Visibility: registry.VisibilityPrivate}})
	mustSeedGrants(t, srv, "alice", "site", "writers = [\""+bob.ULID+"\"]\n")
	res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site",
		`{"visibility":"public"}`, adminToken)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out["visibility"] != "public" {
		t.Errorf("visibility = %v; want public", out["visibility"])
	}
	if out["namespace"] != "alice" || out["name"] != "site" {
		t.Errorf("ns/name = %v/%v; want alice/site", out["namespace"], out["name"])
	}
	if out["created_at"] != "2026-01-01T00:00:00Z" {
		t.Errorf("created_at = %v; want preserved from rec", out["created_at"])
	}
	collabs, _ := out["collaborators"].([]any)
	if len(collabs) != 1 {
		t.Errorf("collaborators = %+v; want 1 from rec", collabs)
	}
}
