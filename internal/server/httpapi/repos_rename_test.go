package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// PATCH {"name"} renames the repo within its namespace: the envelope comes
// back under the new name, the old name redirects, the rename is audited
// (for an owner as well as an admin), and a writer cannot rename.
func TestRepoRenamePatch(t *testing.T) {
	t.Parallel()
	alice, bob := aliceUser(), bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, nil)
	for _, name := range []string{"site", "taken"} {
		res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"`+name+`","seed":true}`, aliceToken)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("create %s = %d %s", name, res.StatusCode, body)
		}
	}
	ctx := context.Background()
	before, _ := srv.repos.Get(ctx, "alice", "site")
	if err := srv.repos.SetGrant(ctx, "alice", "site", bob.ULID, registry.RoleWrite, alice.ULID); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, body, token, code string
		status                  int
	}{
		{"writer", `{"name":"site2"}`, bobToken, "forbidden", 403},
		{"invalid", `{"name":"bad name"}`, aliceToken, "invalid_name", 400},
		{"same", `{"name":"site"}`, aliceToken, "same_name", 400},
		{"taken", `{"name":"taken"}`, aliceToken, "name_taken", 409},
		{"two changes", `{"name":"site2","visibility":"public"}`, aliceToken, "one_change", 400},
	} {
		res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", tc.body, tc.token)
		if res.StatusCode != tc.status {
			t.Fatalf("%s: status %d; want %d", tc.name, res.StatusCode, tc.status)
		}
		if code := errCode(t, res); code != tc.code {
			t.Errorf("%s: code %q; want %s", tc.name, code, tc.code)
		}
	}

	res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"name":"site-archive"}`, aliceToken)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("rename = %d %s", res.StatusCode, body)
	}
	if got := readJSON(t, res)["qualified_name"]; got != "alice/site-archive" {
		t.Errorf("envelope qualified_name = %v", got)
	}
	after, ok := srv.repos.ByID(ctx, before.ID)
	if !ok || after.Name != "site-archive" || len(after.WriteCollabs) != 1 {
		t.Fatalf("renamed repo = %+v, %v; want site-archive with its grant", after, ok)
	}
	if d, err := srv.repos.Redirect(ctx, "alice", "site"); err != nil || d.RepoID != before.ID {
		t.Fatalf("redirect of the old name = %+v, %v", d, err)
	}
	audits := auditArgsFor(t, srv, "repo.rename")
	if len(audits) != 1 || !strings.Contains(strings.ReplaceAll(audits[0], " ", ""), `"from":"site"`) {
		t.Fatalf("audit rows = %v", audits)
	}
}

// A repo whose GitHub link has no repository id cannot be renamed until
// the id is recorded, and the refusal says how.
func TestRepoRenameRefusesUnpinnedGitHubLink(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
	res.Body.Close()
	if err := srv.repos.SetGitHubLink(context.Background(), "alice", "site",
		registry.GitHubLink{Owner: "alice", Repo: "site", InstallationID: 7, MirrorEnabled: true}); err != nil {
		t.Fatal(err)
	}
	res = doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"name":"site2"}`, aliceToken)
	if res.StatusCode != 409 {
		t.Fatalf("status %d; want 409", res.StatusCode)
	}
	body := readJSON(t, res)
	e, _ := body["error"].(map[string]any)
	if e["code"] != "github_link_unpinned" || !strings.Contains(e["message"].(string), "gs repo resync-github") {
		t.Fatalf("refusal = %v", body)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "site"); !ok {
		t.Fatal("the refused rename renamed the repo")
	}
}

// getNoFollow does req without following redirects.
func getNoFollow(t *testing.T, method, url, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

// After a rename the old name redirects the API (307) to the new one and
// serves git the renamed repo, with X-GS-Repo-Moved, for callers who can
// read it; anyone else gets the missing-repo answer. Once a repo is
// created at the old name, the name is that repo's.
func TestRenamedRepoOldNameRedirects(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, eve}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
	res.Body.Close()
	res = doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"name":"site-archive"}`, aliceToken)
	if res.StatusCode != 200 {
		t.Fatalf("rename = %d", res.StatusCode)
	}

	api := getNoFollow(t, "GET", ts.URL+"/api/v1/repos/alice/site/reviews?status=open", aliceToken)
	if api.StatusCode != http.StatusTemporaryRedirect ||
		api.Header.Get("Location") != "/api/v1/repos/alice/site-archive/reviews?status=open" ||
		api.Header.Get(RepoMovedHeader) != "alice/site-archive" {
		t.Fatalf("API = %d %q %q", api.StatusCode, api.Header.Get("Location"), api.Header.Get(RepoMovedHeader))
	}
	// Git is served the renamed repo under the old name.
	git := getNoFollow(t, "GET", ts.URL+"/alice/site.git/info/refs?service=git-upload-pack", aliceToken)
	if git.StatusCode != http.StatusOK || git.Header.Get(RepoMovedHeader) != "alice/site-archive" {
		t.Fatalf("git = %d %q", git.StatusCode, git.Header.Get(RepoMovedHeader))
	}
	// The repo is private: someone who cannot read it learns nothing.
	if res := getNoFollow(t, "GET", ts.URL+"/api/v1/repos/alice/site", eveToken); res.StatusCode != 404 || res.Header.Get(RepoMovedHeader) != "" {
		t.Fatalf("stranger = %d %q; want 404", res.StatusCode, res.Header.Get(RepoMovedHeader))
	}
	if res := getNoFollow(t, "GET", ts.URL+"/api/v1/repos/alice/site", ""); res.StatusCode != 401 {
		t.Fatalf("anonymous = %d; want 401", res.StatusCode)
	}

	// A repo created at the old name takes it: no redirect from then on.
	res = doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("create at the old name = %d", res.StatusCode)
	}
	if res := getNoFollow(t, "GET", ts.URL+"/api/v1/repos/alice/site", aliceToken); res.StatusCode != 200 || res.Header.Get(RepoMovedHeader) != "" {
		t.Fatalf("old name after reuse = %d %q; want the new repo", res.StatusCode, res.Header.Get(RepoMovedHeader))
	}
	fresh, _ := srv.repos.Get(context.Background(), "alice", "site")
	if taken, err := srv.repos.TakenOver(context.Background(), fresh.ID); err != nil || len(taken) != 1 || taken[0].RepoName != "site-archive" {
		t.Fatalf("TakenOver = %+v, %v", taken, err)
	}
}

// A repo created with first_review gives its first review that number;
// PATCH first_review works only while the repo has no reviews.
func TestRepoFirstReview(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true,"first_review":0}`, aliceToken)
	res.Body.Close()
	if res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"bad","first_review":-3}`, aliceToken); res.StatusCode != 400 || errCode(t, res) != "invalid_first_review" {
		t.Fatalf("negative first_review = %d", res.StatusCode)
	}
	res = doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"fresh","seed":true,"first_review":5000}`, aliceToken)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("create with first_review = %d %s", res.StatusCode, body)
	}
	res.Body.Close()
	ctx := context.Background()
	fresh, _ := srv.repos.Get(ctx, "alice", "fresh")
	counter := func(rec *registry.Repo) int {
		t.Helper()
		st, err := store.RepoAdmins().State(ctx, store.Repo{ID: rec.ID, Bare: registeredBare(t, srv, rec.Namespace, rec.Name)})
		if err != nil {
			t.Fatal(err)
		}
		return st.NextReview
	}
	if got := counter(fresh); got != 4999 {
		t.Fatalf("review counter after first_review 5000 = %d; want 4999 (next is R5000)", got)
	}
	if res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"first_review":200}`, aliceToken); res.StatusCode != 200 {
		t.Fatalf("PATCH first_review on an empty repo = %d", res.StatusCode)
	}
	site, _ := srv.repos.Get(ctx, "alice", "site")
	if got := counter(site); got != 199 {
		t.Fatalf("review counter after PATCH first_review 200 = %d; want 199", got)
	}
	if res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"first_review":0}`, aliceToken); res.StatusCode != 400 {
		t.Fatalf("PATCH first_review 0 = %d; want 400", res.StatusCode)
	}
}
