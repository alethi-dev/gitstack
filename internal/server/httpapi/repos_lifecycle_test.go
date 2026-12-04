package httpapi

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestRepoCreateSeedMakesUsableRepo: a seeded create leaves a bare repo
// whose main holds one commit. (The hook stubs a volume repo carries are
// TestRepoCreateInstallsHookStubs's; under the storage core a push runs
// the core's hooks folder, which no repo holds.)
func TestRepoCreateSeedMakesUsableRepo(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), `"clone_url"`) {
		t.Fatalf("create = %d %s", res.StatusCode, body)
	}
	bare := registeredBare(t, srv, "alice", "site")
	if tip := refTip(t, bare, "refs/heads/main"); tip == "" {
		t.Fatal("seeded create left main without a commit")
	}
}

// TestRepoCreateNeverAdoptsLeftoverDir: a folder left at the name's
// pre-#304 place (a repo deleted before the move to stable ids) is never
// adopted. The create mints a fresh id and gets a fresh folder, and the
// leftover stays, untouched, for the operator.
func TestRepoCreateNeverAdoptsLeftoverDir(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	leftover := filepath.Join(srv.cfg.RepoRoot, "alice", "site.git")
	marker := filepath.Join(leftover, "leftover")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site"}`, aliceToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("create next to a leftover dir = %d %s; want 200", res.StatusCode, body)
	}
	bare := registeredBare(t, srv, "alice", "site")
	if bare == leftover {
		t.Fatal("the create adopted the leftover folder")
	}
	if _, err := os.Stat(filepath.Join(bare, "leftover")); !os.IsNotExist(err) {
		t.Errorf("the new repo carries the leftover's content (%v)", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("leftover directory was touched: %v", err)
	}
}

// TestRepoRecreateGetsFreshFolder: deleting a repo and creating it again
// under the same name gives a new id and a new, empty folder; nothing of the
// deleted repo's refs comes back.
func TestRepoRecreateGetsFreshFolder(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	create := func() {
		t.Helper()
		res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("create = %d %s", res.StatusCode, body)
		}
	}
	create()
	first, _ := srv.repos.Get(context.Background(), "alice", "site")
	firstBare := registeredBare(t, srv, "alice", "site")
	if err := srv.deleteRepoStorage(context.Background(), "alice", "site"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(firstBare); !os.IsNotExist(err) {
		t.Fatalf("deleted repo's folder survived (%v)", err)
	}
	create()
	second, _ := srv.repos.Get(context.Background(), "alice", "site")
	if second.ID == first.ID {
		t.Fatalf("recreated repo kept id %s", first.ID)
	}
	if bare := registeredBare(t, srv, "alice", "site"); bare == firstBare {
		t.Fatalf("recreated repo reuses folder %s", bare)
	}
}

// TestGitHubRepoCreateLinksAndSetsDefaultBranch: the GitHub-linked create
// leaves an empty bare repo whose HEAD names GitHub's default branch.
func TestGitHubRepoCreateLinksAndSetsDefaultBranch(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}
	res := doAuthPOST(t, ts, "/api/v1/repos/create/github", `{"namespace":"alice","name":"site"}`, aliceToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("create = %d %s", res.StatusCode, body)
	}
	bare := registeredBare(t, srv, "alice", "site")
	head, err := exec.Command("git", "--git-dir", bare, "symbolic-ref", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(head)) != "refs/heads/main" {
		t.Errorf("HEAD = %q, %v; want refs/heads/main", head, err)
	}
}

// TestGitHubRepoCreateFirstReview: the GitHub-linked create takes
// first_review like the plain create, and refuses a bad one before it
// creates anything on GitHub.
func TestGitHubRepoCreateFirstReview(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}

	bad := doAuthPOST(t, ts, "/api/v1/repos/create/github", `{"namespace":"alice","name":"bad","first_review":-3}`, aliceToken)
	if bad.StatusCode != http.StatusBadRequest || errCode(t, bad) != "invalid_first_review" {
		t.Fatalf("negative first_review = %d", bad.StatusCode)
	}
	if entries, _ := os.ReadDir(ghRoot); len(entries) != 0 {
		t.Fatalf("a refused first_review still created on GitHub: %v", entries)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/create/github", `{"namespace":"alice","name":"site","first_review":5000}`, aliceToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("create = %d %s", res.StatusCode, body)
	}
	rec, _ := srv.repos.Get(context.Background(), "alice", "site")
	st, err := store.RepoAdmins().State(context.Background(), store.Repo{ID: rec.ID, Bare: registeredBare(t, srv, "alice", "site")})
	if err != nil {
		t.Fatal(err)
	}
	if st.NextReview != 4999 {
		t.Fatalf("review counter = %d; want 4999 (next is R5000)", st.NextReview)
	}
}

// TestRepoDeleteRemovesDirAndRow: a delete removes the bare directory and
// the registry row, so the name can be created again from scratch.
func TestRepoDeleteRemovesDirAndRow(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("create = %d", res.StatusCode)
	}
	req, _ := http.NewRequest("DELETE", ts.URL+"/api/v1/repos/alice/site", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	del, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	del.Body.Close()
	if del.StatusCode != 200 {
		t.Fatalf("delete = %d", del.StatusCode)
	}
	if _, err := os.Stat(registeredBare(t, srv, "alice", "site")); !os.IsNotExist(err) {
		t.Errorf("bare dir survived delete: %v", err)
	}
	if _, ok := srv.repos.Get(req.Context(), "alice", "site"); ok {
		t.Error("registry row survived delete")
	}
	again := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site"}`, aliceToken)
	again.Body.Close()
	if again.StatusCode != 200 {
		t.Fatalf("recreate after delete = %d", again.StatusCode)
	}
}
