package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// orgImportServer boots a local-provider test server whose upstream root holds
// a bare repo at <owner>/<repo>.git, creates an org namespace "acme" with
// alice seeded in the given role, and returns the base URL, options, alice's
// ULID, and her session id.
func orgImportServer(t *testing.T, upstreamOwner, upstreamRepo, aliceRole string) (string, uiserver.Options, string, string) {
	t.Helper()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, upstreamOwner, upstreamRepo+".git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "git", "init", "--bare", "--initial-branch=trunk", upstream)
	seedBareGitRepo(t, upstream)

	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: upstreamRoot})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	// Alice signed up with GitHub: an import asks GitHub, with her own
	// token, whether she is an admin of the repository.
	if err := opts.Users.Add(context.Background(), users.User{
		ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z",
		GitHubID: 1, GitHubLogin: "alice",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", DisplayName: "Acme Inc",
		CreatedByULID: uid, CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if aliceRole == registry.OrgRoleOwner {
		if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", uid, "2026-05-22T00:00:00Z"); err != nil {
			t.Fatalf("SeedOwner: %v", err)
		}
	} else if aliceRole != "" {
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: "acme", UserULID: uid, Role: aliceRole, CreatedAt: "2026-05-22T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgMembers.Upsert: %v", err)
		}
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	return hs.URL, opts, uid, sid
}

func postImport(t *testing.T, base, sid, ns, repo string) *http.Response {
	t.Helper()
	form := url.Values{"github_repo": {repo}}
	req, _ := http.NewRequest(http.MethodPost, base+"/"+ns+"/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /%s/import/github: %v", ns, err)
	}
	return resp
}

// TestHandleNamespace_ImportIntoOrgByManager: an org owner imports a matching
// GitHub repo (owner == org handle) directly into the org namespace, owned by
// the importing viewer.
func TestHandleNamespace_ImportIntoOrgByManager(t *testing.T) {
	t.Parallel()
	base, opts, uid, sid := orgImportServer(t, "acme", "widget", registry.OrgRoleOwner)

	resp := postImport(t, base, sid, "acme", "acme/widget")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `data-imported="true"`) {
		t.Errorf("missing data-imported=true\nbody:\n%s", body)
	}
	rec, ok := opts.Repos.Get(context.Background(), "acme", "widget")
	if !ok {
		t.Fatal("repo not created in org namespace")
	}
	if rec.OwnerULID != uid {
		t.Errorf("OwnerULID = %q; want %q (importer)", rec.OwnerULID, uid)
	}
	if rec.GitHubLink.Owner != "acme" {
		t.Errorf("GitHubLink.Owner = %q; want acme", rec.GitHubLink.Owner)
	}
}

// TestHandleNamespace_ImportIntoOrgByAdmin: an org admin (not owner) may also
// import into the org.
func TestHandleNamespace_ImportIntoOrgByAdmin(t *testing.T) {
	t.Parallel()
	base, opts, uid, sid := orgImportServer(t, "acme", "widget", registry.OrgRoleAdmin)

	resp := postImport(t, base, sid, "acme", "acme/widget")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 200\n%s", resp.StatusCode, body)
	}
	rec, ok := opts.Repos.Get(context.Background(), "acme", "widget")
	if !ok {
		t.Fatal("repo not created by org admin")
	}
	if rec.OwnerULID != uid {
		t.Errorf("OwnerULID = %q; want %q (importer)", rec.OwnerULID, uid)
	}
}

// TestHandleNamespace_ImportIntoOrgRejectsNonManager: a plain org member gets
// the same 404 the org settings page gives, and imports nothing.
func TestHandleNamespace_ImportIntoOrgRejectsNonManager(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgImportServer(t, "acme", "widget", registry.OrgRoleMember)

	resp := postImport(t, base, sid, "acme", "acme/widget")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 404\n%s", resp.StatusCode, body)
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); ok {
		t.Error("plain member imported a repo into the org")
	}
}

// TestHandleNamespace_ImportIntoOrgRejectsOutsider: a non-member gets a 404 too
// (the management surface is never revealed).
func TestHandleNamespace_ImportIntoOrgRejectsOutsider(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgImportServer(t, "acme", "widget", "")

	resp := postImport(t, base, sid, "acme", "acme/widget")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 404\n%s", resp.StatusCode, body)
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); ok {
		t.Error("outsider imported a repo into the org")
	}
}

// TestHandleNamespace_ImportIntoOrgRejectsNonMatchingOwner: a manager may not
// pull a repo owned by a different GitHub account into the org namespace.
func TestHandleNamespace_ImportIntoOrgRejectsNonMatchingOwner(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgImportServer(t, "other", "widget", registry.OrgRoleOwner)

	resp := postImport(t, base, sid, "acme", "other/widget")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "Only repositories owned by the acme GitHub organization can be imported here.") {
		t.Errorf("missing non-matching-owner error\nbody:\n%s", body)
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); ok {
		t.Error("non-matching-owner repo was imported into the org")
	}
	if _, ok := opts.Repos.Get(context.Background(), "other", "widget"); ok {
		t.Error("repo imported under the other owner's namespace")
	}
}

func postCreate(t *testing.T, base, sid, ns, name, owner string) *http.Response {
	t.Helper()
	form := url.Values{"name": {name}, "github_owner": {owner}, "visibility": {"private"}}
	req, _ := http.NewRequest(http.MethodPost, base+"/"+ns+"/create/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /%s/create/github: %v", ns, err)
	}
	return resp
}

// TestHandleNamespace_CreateIntoOrgByManager: an org owner creates a repo under
// the org's GitHub account, landing in the org namespace under their ULID.
func TestHandleNamespace_CreateIntoOrgByManager(t *testing.T) {
	t.Parallel()
	// upstreamOwner/repo is unused for create (CreateRepo makes the bare repo),
	// but orgImportServer seeds one; a throwaway path keeps the fixture happy.
	base, opts, uid, sid := orgImportServer(t, "seed", "seed", registry.OrgRoleOwner)

	resp := postCreate(t, base, sid, "acme", "widget", "acme")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 200\n%s", resp.StatusCode, body)
	}
	rec, ok := opts.Repos.Get(context.Background(), "acme", "widget")
	if !ok {
		t.Fatal("repo not created in org namespace")
	}
	if rec.OwnerULID != uid {
		t.Errorf("OwnerULID = %q; want %q (creator)", rec.OwnerULID, uid)
	}
	if rec.GitHubLink.Owner != "acme" {
		t.Errorf("GitHubLink.Owner = %q; want acme", rec.GitHubLink.Owner)
	}
}

// TestHandleNamespace_CreateIntoOrgRejectsNonMatchingOwner: a manager cannot
// create a repo under a different GitHub account and link it into the org.
func TestHandleNamespace_CreateIntoOrgRejectsNonMatchingOwner(t *testing.T) {
	t.Parallel()
	base, opts, _, sid := orgImportServer(t, "seed", "seed", registry.OrgRoleOwner)

	resp := postCreate(t, base, sid, "acme", "widget", "other")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "must be created under the acme GitHub account") {
		t.Errorf("missing non-matching-owner error\nbody:\n%s", body)
	}
	if _, ok := opts.Repos.Get(context.Background(), "acme", "widget"); ok {
		t.Error("repo created despite mismatched GitHub owner")
	}
}
