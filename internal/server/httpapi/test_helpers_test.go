package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// must runs c and fatals with combined output on error. Shared across the
// server package's tests.
func must(t *testing.T, c *exec.Cmd) {
	t.Helper()
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", c.Args, err, out)
	}
}

// createdRepo is the bare repo repo.Create makes, made once by repo.Create
// itself so each fixture repo is a directory copy instead of a git init.
var createdRepo = gittest.NewTemplate(func(t *testing.T, dir string) struct{} {
	root := t.TempDir()
	if err := repotest.Create(root, "tester", "template"); err != nil {
		t.Fatalf("create template repo: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repotest.Path(root, "tester", "template"), dir); err != nil {
		t.Fatal(err)
	}
	return struct{}{}
})

// mustCreateBareRepo puts a copy of createdRepo at <root>/<ns>/<name>.git,
// the state repotest.Create(root, ns, name) leaves.
func mustCreateBareRepo(t *testing.T, root, ns, name string) {
	t.Helper()
	p := repotest.Path(root, ns, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	createdRepo.CopyTo(t, p)
}

// mustCreateRepo creates a fresh bare repo under <RepoRoot>/<ns>/<name>.git AND
// registers it in the server's repos store with the supplied owner ULID.
func mustCreateRepo(t *testing.T, srv *Server, ns, name string) {
	t.Helper()
	mustCreateBareRepo(t, srv.cfg.RepoRoot, ns, name)
	owner := ""
	if u, ok := srv.users.ByHandle(context.Background(), ns); ok {
		owner = u.ULID
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:         repotest.ID(ns, name),
		Namespace:  ns,
		Name:       name,
		OwnerULID:  owner,
		CreatedAt:  "2026-05-19T00:00:00Z",
		Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("seed repo %s/%s: %v", ns, name, err)
	}
}

// mustAddRepoWriter grants ulid write on ns/name, registering the user
// first when the test has not: a grant to an unknown user grants nothing.
func mustAddRepoWriter(t *testing.T, srv *Server, ns, name, ulid string) {
	t.Helper()
	if _, ok := srv.users.ByULID(context.Background(), ulid); !ok {
		handle := "writer-" + strings.ToLower(ulid[len(ulid)-6:])
		if err := srv.users.Add(context.Background(), users.User{ULID: ulid, Handle: handle,
			CreatedAt: "2026-05-19T00:00:00Z"}); err != nil {
			t.Fatalf("register writer user %s: %v", ulid, err)
		}
	}
	if err := srv.repos.SetGrant(context.Background(), ns, name, ulid, registry.RoleWrite, ""); err != nil {
		t.Fatalf("grant %s write on %s/%s: %v", ulid, ns, name, err)
	}
}

// mustSeedGrants replaces ns/name's grants with the ones body lists, written
// the way owners.toml used to be (owners, writers, readers; each a handle or
// a user ULID), so tests can state a grant set in one line. A principal that
// names no user is skipped, as the file skipped it.
func mustSeedGrants(t *testing.T, srv *Server, ns, name, body string) {
	t.Helper()
	var f struct {
		Owners  []string `toml:"owners"`
		Writers []string `toml:"writers"`
		Readers []string `toml:"readers"`
	}
	if err := toml.Unmarshal([]byte(body), &f); err != nil {
		t.Fatalf("grants body: %v", err)
	}
	rec, ok := srv.repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("mustSeedGrants: no repo %s/%s", ns, name)
	}
	// Tests that seed grants usually read the repo next; give them one.
	if bare := registeredBare(t, srv, ns, name); !fileExists(bare) {
		if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, ns, name, repo.CreateOptions{}); err != nil {
			t.Fatalf("create bare %s/%s: %v", ns, name, err)
		}
	}
	for _, list := range [][]string{rec.OwnerCollabs, rec.WriteCollabs, rec.ReadCollabs} {
		for _, u := range list {
			if _, err := srv.repos.RemoveGrant(context.Background(), ns, name, u); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Lowest role first, so a principal listed twice keeps the highest.
	for _, g := range []struct {
		principals []string
		role       registry.Role
	}{{f.Readers, registry.RoleRead}, {f.Writers, registry.RoleWrite}, {f.Owners, registry.RoleOwner}} {
		for _, p := range g.principals {
			u, ok := srv.users.ByULID(context.Background(), p)
			if !ok {
				u, ok = srv.users.ByHandle(context.Background(), strings.ToLower(p))
			}
			if !ok || u.ULID == rec.OwnerULID {
				continue
			}
			if err := srv.repos.SetGrant(context.Background(), ns, name, u.ULID, g.role, ""); err != nil {
				t.Fatalf("grant %s on %s/%s: %v", p, ns, name, err)
			}
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// mustSeedOwnersFileInGit commits body as .gitstack/owners.toml onto ns/name's
// main (creating the bare repo if needed), for tests that pin that the file
// grants nothing.
func mustSeedOwnersFileInGit(t *testing.T, srv *Server, ns, name, body string) {
	t.Helper()
	bare := registeredBare(t, srv, ns, name)
	if _, err := os.Stat(bare); err != nil {
		if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, ns, name, repo.CreateOptions{}); err != nil {
			t.Fatalf("create bare %s/%s: %v", ns, name, err)
		}
	}
	seedOwnersFileOnMain(t, bare, body)
}

// doAuthPATCH issues an authenticated PATCH request against the test server.
func doAuthPATCH(t *testing.T, ts *httptest.Server, path, body, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("PATCH", ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// seedPublicRepo inserts a Repo with Visibility=public directly into the
// server's registry store. Used by tests that need to exercise anonymous
// read paths without going through handleRepoCreate.
func seedPublicRepo(t *testing.T, srv *Server, ns, name string) {
	t.Helper()
	mustCreateBareRepo(t, srv.cfg.RepoRoot, ns, name)
	owner := ""
	if u, ok := srv.users.ByHandle(context.Background(), ns); ok {
		owner = u.ULID
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:         repotest.ID(ns, name),
		Namespace:  ns,
		Name:       name,
		OwnerULID:  owner,
		CreatedAt:  "2026-05-29T00:00:00Z",
		Visibility: registry.VisibilityPublic,
	}); err != nil {
		t.Fatalf("seed public repo %s/%s: %v", ns, name, err)
	}
}

// registeredBare is where the repo registered as ns/name lives under srv's
// root: its registered id's folder. A name with no row yet reads as its
// test id's folder (repotest), where fixtures place repos they register
// afterwards.
func registeredBare(t testing.TB, srv *Server, ns, name string) string {
	t.Helper()
	if rec, ok := srv.repos.Get(context.Background(), ns, name); ok {
		bare, err := repo.Dir(srv.cfg.RepoRoot, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return bare
	}
	return repotest.Path(srv.cfg.RepoRoot, ns, name)
}
