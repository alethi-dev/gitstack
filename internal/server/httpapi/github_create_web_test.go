package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// The dashboard's "New GitHub repo" form (POST /{ns}/create/github) and gs
// repo create --github are one create, the same way the import is
// (github_import_web_test.go). The form used to carry its own copy that ran
// outside the create/import admission pool.

// createRepo submits the create form on ns's page.
func (post webForms) createRepo(ns, name, githubOwner string) (int, string) {
	return post("/"+ns+"/create/github", url.Values{
		"name": {name}, "github_owner": {githubOwner}, "visibility": {"private"},
	})
}

// assertNotCreated fails when a refused create left a GitStack repo or a
// GitHub-side repo (the local provider's <upstreamRoot>/<owner>/<name>.git).
func assertNotCreated(t *testing.T, srv *Server, upstreamRoot, ns, owner, name string) {
	t.Helper()
	if _, ok := srv.repos.Get(context.Background(), ns, name); ok {
		t.Errorf("refused web create still registered %s/%s", ns, name)
	}
	if _, err := os.Stat(filepath.Join(upstreamRoot, owner, name+".git")); !os.IsNotExist(err) {
		t.Errorf("refused web create made the GitHub-side repo (stat err = %v)", err)
	}
}

// With the create/import pool full (#199), the form is turned away before
// any GitHub-side work, so no GitHub repo is orphaned.
func TestWebGitHubCreateRefusedWhenPoolFull(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	srv, ts := localImportServer(t, upstreamRoot, nil)
	holdCreateImportPool(t, srv)
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.createRepo("alice", "newrepo", "alice")
	if !strings.Contains(body, "Too many repository creates or imports") {
		t.Errorf("card does not explain the overload:\n%s", body)
	}
	assertNotCreated(t, srv, upstreamRoot, "alice", "alice", "newrepo")
}

// The repo-count cap, through the real plan gate, fires before any
// GitHub-side work.
func TestWebGitHubCreateRefusedAtRepoCap(t *testing.T) {
	t.Parallel()
	srv, ts, upstreamRoot := importQuotaServer(t, plans.TierFree)
	srv.cfg.GitHubApp.Mode = "local"
	for i := 0; i <= plans.For(plans.TierFree).MaxRepos; i++ {
		name := "r" + strconv.Itoa(i)
		if err := srv.repos.Create(context.Background(), registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: "u",
			CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
		}); err != nil {
			t.Fatal(err)
		}
	}
	web := mountWebForms(t, srv, ts, "alice")

	_, body := web.createRepo("alice", "newrepo", "alice")
	if !strings.Contains(body, "fair-use repository limit") {
		t.Errorf("card does not explain the repo cap:\n%s", body)
	}
	assertNotCreated(t, srv, upstreamRoot, "alice", "alice", "newrepo")
}

func TestWebGitHubCreateSucceeds(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	srv, ts := localImportServer(t, upstreamRoot, nil)
	web := mountWebForms(t, srv, ts, "alice")

	code, body := web.createRepo("alice", "newrepo", "alice")
	if code != http.StatusOK {
		t.Fatalf("status = %d. body=%s", code, body)
	}
	rec, ok := srv.repos.Get(context.Background(), "alice", "newrepo")
	if !ok {
		t.Fatalf("web create did not register the repo:\n%s", body)
	}
	if rec.GitHubLink.Owner != "alice" || rec.GitHubLink.Repo != "newrepo" {
		t.Errorf("GitHubLink = %+v; want a link to alice/newrepo", rec.GitHubLink)
	}
}

// The org rule the web form always had now holds on the API too: a repo in
// an org namespace is created under the org's GitHub account and no other.
func TestGitHubRepoCreateIntoOrgRefusesOtherGitHubOwner(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	srv, ts := localImportServer(t, upstreamRoot, nil)
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	if err := srv.orgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: alice.ULID, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.orgMembers.SeedOwner(context.Background(), "acme", alice.ULID, "t"); err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/create/github",
		`{"namespace":"acme","name":"widget","github_owner":"alice"}`, aliceToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", res.StatusCode)
	}
	if code := errorCode(t, res); code != "invalid_github_owner" {
		t.Errorf("error = %q; want invalid_github_owner", code)
	}
	assertNotCreated(t, srv, upstreamRoot, "acme", "alice", "widget")
}
