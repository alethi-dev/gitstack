package httpapi

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestRepoGetByAccess walks GET /api/v1/repos/{ns}/{name} through every
// access level. Anyone who can read the repo gets its name, owner,
// visibility and default branch; only a repo admin (its owner, an owner
// collaborator, a site admin) also gets the management detail
// (github_mirror: the GitHub App installation id and mirror status, and the
// collaborator access list). A non-reader of a private repo is answered as
// if it did not exist (repo_existence_oracle_test.go covers the bytes).
func TestRepoGetByAccess(t *testing.T) {
	t.Parallel()
	alice := aliceUser() // owner
	bob := bobUser()     // write collaborator
	eve := eveUser()     // read collaborator on the private repo, stranger elsewhere
	admin := adminUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob, eve, admin}, []registry.Repo{
		{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPublic},
		{ID: repotest.ID("alice", "vault"), Namespace: "alice", Name: "vault", OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate},
		{ID: repotest.ID("alice", "attic"), Namespace: "alice", Name: "attic", OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate},
	})
	if err := srv.repos.SetGitHubLink(context.Background(), "alice", "site", registry.GitHubLink{Owner: "alice", Repo: "site", RepoID: 4242, InstallationID: 99}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	mustSeedGrants(t, srv, "alice", "site", "writers = [\""+bob.ULID+"\"]\n")
	mustSeedGrants(t, srv, "alice", "vault", "writers = [\""+bob.ULID+"\"]\nreaders = [\""+eve.ULID+"\"]\n")

	get := func(path, token string) *http.Response {
		t.Helper()
		if token == "" {
			res, err := http.Get(ts.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		return doAuthGET(t, ts, path, token)
	}
	for _, tc := range []struct {
		name, repo, token string
		want              int
		full              bool
		visibility        string
	}{
		{"anonymous on public", "site", "", http.StatusOK, false, "public"},
		{"writer on public", "site", bobToken, http.StatusOK, false, "public"},
		{"stranger on public", "site", eveToken, http.StatusOK, false, "public"},
		{"owner on public", "site", aliceToken, http.StatusOK, true, "public"},
		{"site admin on public", "site", adminToken, http.StatusOK, true, "public"},
		{"anonymous on private", "vault", "", http.StatusUnauthorized, false, ""},
		{"reader on private", "vault", eveToken, http.StatusOK, false, "private"},
		{"writer on private", "vault", bobToken, http.StatusOK, false, "private"},
		{"owner on private", "vault", aliceToken, http.StatusOK, true, "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := get("/api/v1/repos/alice/"+tc.repo, tc.token)
			if res.StatusCode != tc.want {
				res.Body.Close()
				t.Fatalf("status = %d; want %d", res.StatusCode, tc.want)
			}
			if tc.want != http.StatusOK {
				res.Body.Close()
				return
			}
			body := readJSON(t, res)
			if body["qualified_name"] != "alice/"+tc.repo || body["default_branch"] != "main" || body["visibility"] != tc.visibility {
				t.Errorf("read fields = %v", body)
			}
			_, hasMirror := body["github_mirror"]
			_, hasCollabs := body["collaborators"]
			if hasMirror != tc.full || hasCollabs != tc.full {
				t.Errorf("github_mirror present %v, collaborators present %v; want %v (body %v)", hasMirror, hasCollabs, tc.full, body)
			}
			if tc.full && tc.repo == "site" {
				if body["github_mirror"] == nil {
					t.Errorf("admin response github_mirror is null")
				}
				if collabs, _ := body["collaborators"].([]any); len(collabs) != 1 {
					t.Errorf("admin collaborators = %v; want 1", body["collaborators"])
				}
			}
		})
	}

	// A stranger on a private repo (eve has no grant on attic) gets
	// exactly what a repo that does not exist gets.
	for _, token := range []string{"", eveToken} {
		attic := get("/api/v1/repos/alice/attic", token)
		ghost := get("/api/v1/repos/alice/ghost", token)
		atticBody, _ := io.ReadAll(attic.Body)
		ghostBody, _ := io.ReadAll(ghost.Body)
		attic.Body.Close()
		ghost.Body.Close()
		want := http.StatusNotFound
		if token == "" {
			want = http.StatusUnauthorized
		}
		if attic.StatusCode != want || attic.StatusCode != ghost.StatusCode || string(atticBody) != string(ghostBody) {
			t.Errorf("token %q: private repo %d %q vs missing repo %d %q; want both %d and identical",
				token, attic.StatusCode, atticBody, ghost.StatusCode, ghostBody, want)
		}
	}
}
