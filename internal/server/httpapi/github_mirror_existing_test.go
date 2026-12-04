package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// mirrorExistingFixture is tester/app, an existing repo with no GitHub link
// and branches main and feat, on a server in local GitHub App mode whose
// "GitHub" lives under ghRoot. wrap, when set, wraps the local provider.
func mirrorExistingFixture(t *testing.T, wrap func(githubapp.Provider) githubapp.Provider) (ts string, srv *Server, ghRoot, mainTip, featTip string) {
	t.Helper()
	server, s := newTestServer(t)
	mustCreateRepo(t, s, "tester", "app")
	forge := repotest.Path(s.cfg.RepoRoot, "tester", "app")
	mainTip = commitFile(t, forge, "", "m.txt", "m\n")
	mustUpdateRef(t, forge, "refs/heads/main", mainTip)
	featTip = commitFile(t, forge, mainTip, "f.txt", "f\n")
	mustUpdateRef(t, forge, "refs/heads/feat", featTip)

	ghRoot = t.TempDir()
	var provider githubapp.Provider
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		provider = wrap(provider)
	}
	s.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}
	s.WithGitHubApp(provider, nil, testMirror(t, s.cfg.RepoRoot, s.repos, provider))
	return server.URL, s, ghRoot, mainTip, featTip
}

type mirrorCreateResponse struct {
	GitHubURL      string   `json:"github_url"`
	PendingInstall bool     `json:"pending_install"`
	Pushing        []string `json:"pushing"`
	Error          struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			InstallURL string `json:"install_url"`
		} `json:"details"`
	} `json:"error"`
}

func postMirrorGitHub(t *testing.T, ts, repo, token, body string) (int, mirrorCreateResponse) {
	t.Helper()
	req, _ := http.NewRequest("POST", ts+"/api/v1/repos/"+repo+"/mirror/github", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out mirrorCreateResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %d %s: %v", res.StatusCode, raw, err)
	}
	return res.StatusCode, out
}

func waitGitHubTip(t *testing.T, gh, ref, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ghTip(t, gh, ref) == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("GitHub %s = %q; want %s", ref, ghTip(t, gh, ref), want)
}

// The happy path: the repo's owner mirrors it with every default. GitHub
// gets tester/app (the namespace, which the app is installed on), private,
// with every branch, and the repo is linked to it.
func TestMirrorExistingRepoToGitHub(t *testing.T) {
	t.Parallel()
	ts, srv, ghRoot, mainTip, featTip := mirrorExistingFixture(t, nil)
	status, out := postMirrorGitHub(t, ts, "tester/app", "test-token", `{}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d (%+v); want 200", status, out.Error)
	}
	if out.GitHubURL != "https://github.com/tester/app" || out.PendingInstall {
		t.Fatalf("response = %+v; want github.com/tester/app, not pending", out)
	}
	if !slices.Equal(out.Pushing, []string{"main", "feat"}) {
		t.Errorf("pushing = %v; want main first, then feat", out.Pushing)
	}
	gh := filepath.Join(ghRoot, "tester", "app.git")
	waitGitHubTip(t, gh, "refs/heads/main", mainTip)
	waitGitHubTip(t, gh, "refs/heads/feat", featTip)
	rec, _ := srv.repos.Get(context.Background(), "tester", "app")
	if l := rec.GitHubLink; l.Owner != "tester" || l.Repo != "app" || !l.Configured() || !l.MirrorEnabled {
		t.Fatalf("link = %+v; want a configured mirror to tester/app", l)
	}
	// A second request finds the link and refuses.
	status, out = postMirrorGitHub(t, ts, "tester/app", "test-token", `{}`)
	if status != http.StatusConflict || out.Error.Code != "github_link_exists" {
		t.Fatalf("second mirror = %d %+v; want 409 github_link_exists", status, out.Error)
	}
}

// Owner, name and visibility are the caller's to pick.
func TestMirrorExistingRepoToGitHubOverrides(t *testing.T) {
	t.Parallel()
	ts, srv, ghRoot, mainTip, _ := mirrorExistingFixture(t, nil)
	status, out := postMirrorGitHub(t, ts, "tester/app", "test-token",
		`{"github_owner":"acme","name":"app-mirror","visibility":"public"}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d (%+v); want 200", status, out.Error)
	}
	waitGitHubTip(t, filepath.Join(ghRoot, "acme", "app-mirror.git"), "refs/heads/main", mainTip)
	rec, _ := srv.repos.Get(context.Background(), "tester", "app")
	if rec.GitHubLink.Owner != "acme" || rec.GitHubLink.Repo != "app-mirror" {
		t.Fatalf("link = %+v; want acme/app-mirror", rec.GitHubLink)
	}
	status, out = postMirrorGitHub(t, ts, "tester/app", "test-token", `{"visibility":"internal"}`)
	if status != http.StatusConflict {
		t.Fatalf("after link: %d %+v", status, out.Error)
	}
}

// GitHub already has the name: refused, and GitStack neither links to the
// repository nor pushes into it.
func TestMirrorExistingRepoToGitHubNameTaken(t *testing.T) {
	t.Parallel()
	ts, srv, ghRoot, _, _ := mirrorExistingFixture(t, nil)
	gh := filepath.Join(ghRoot, "tester", "app.git")
	if err := os.MkdirAll(filepath.Dir(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "-q", "--bare", gh))
	status, out := postMirrorGitHub(t, ts, "tester/app", "test-token", `{}`)
	if status != http.StatusConflict || out.Error.Code != "github_repo_exists" {
		t.Fatalf("status = %d %+v; want 409 github_repo_exists", status, out.Error)
	}
	if !strings.Contains(out.Error.Message, "tester/app") {
		t.Errorf("message %q does not name the repository", out.Error.Message)
	}
	if rec, _ := srv.repos.Get(context.Background(), "tester", "app"); rec.GitHubLink.Owner != "" {
		t.Errorf("link = %+v; want none", rec.GitHubLink)
	}
	if tip := ghTip(t, gh, "refs/heads/main"); tip != "" {
		t.Errorf("GitHub main = %s; want the existing repository left alone", tip)
	}
}

// noInstallProvider is a GitHub where the app is installed nowhere.
type noInstallProvider struct{ githubapp.Provider }

func (noInstallProvider) OwnerInstallation(context.Context, string, string) (githubapp.UserInstallation, error) {
	return githubapp.UserInstallation{}, githubapp.ErrInstallationRequired
}

// No installation on the owner: refused with the install URL before
// anything is created on GitHub.
func TestMirrorExistingRepoToGitHubNoInstallation(t *testing.T) {
	t.Parallel()
	ts, _, ghRoot, _, _ := mirrorExistingFixture(t, func(p githubapp.Provider) githubapp.Provider { return noInstallProvider{p} })
	status, out := postMirrorGitHub(t, ts, "tester/app", "test-token", `{"github_owner":"acme"}`)
	if status != http.StatusForbidden || out.Error.Code != "github_app_install_required" {
		t.Fatalf("status = %d %+v; want 403 github_app_install_required", status, out.Error)
	}
	if !strings.HasPrefix(out.Error.Details.InstallURL, "/github/install/start") {
		t.Errorf("install_url = %q; want the install start", out.Error.Details.InstallURL)
	}
	if _, err := os.Stat(filepath.Join(ghRoot, "acme", "app.git")); !os.IsNotExist(err) {
		t.Errorf("GitHub repository created anyway: %v", err)
	}
}

// Over the per-repo size cap an import of it would get: refused.
func TestMirrorExistingRepoToGitHubTooLarge(t *testing.T) {
	t.Parallel()
	ts, srv, ghRoot, _, _ := mirrorExistingFixture(t, nil)
	srv.cfg.Limits.MaxRepoBytes = 1
	status, out := postMirrorGitHub(t, ts, "tester/app", "test-token", `{}`)
	if status != http.StatusRequestEntityTooLarge || out.Error.Code != "repo_too_large" {
		t.Fatalf("status = %d %+v; want 413 repo_too_large", status, out.Error)
	}
	if _, err := os.Stat(filepath.Join(ghRoot, "tester")); !os.IsNotExist(err) {
		t.Errorf("GitHub repository created anyway: %v", err)
	}
}

// A writer is not an owner: they cannot say where the code goes.
func TestMirrorExistingRepoToGitHubNeedsAdmin(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, eve}, []registry.Repo{{
		ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}})
	if err := srv.repos.SetGrant(context.Background(), "alice", "app", eve.ULID, registry.RoleWrite, ""); err != nil {
		t.Fatal(err)
	}
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}
	srv.WithGitHubApp(provider, nil, nil)
	status, out := postMirrorGitHub(t, ts.URL, "alice/app", eveToken, `{}`)
	if status != http.StatusForbidden && status != http.StatusNotFound {
		t.Fatalf("writer: %d %+v; want it refused", status, out.Error)
	}
	if _, err := os.Stat(filepath.Join(ghRoot, "alice")); !os.IsNotExist(err) {
		t.Errorf("GitHub repository created anyway: %v", err)
	}
	if rec, _ := srv.repos.Get(context.Background(), "alice", "app"); rec.GitHubLink.Owner != "" {
		t.Errorf("link = %+v; want none", rec.GitHubLink)
	}
}

// selectedReposProvider is a GitHub whose app installation covers only the
// repositories its owner picked: FindRepo cannot reach a new repository
// until reachable is set.
type selectedReposProvider struct {
	githubapp.Provider
	reachable *atomic.Bool
}

func (p selectedReposProvider) FindRepo(ctx context.Context, ids []int64, owner, name string) (githubapp.RepoInfo, error) {
	if !p.reachable.Load() {
		return githubapp.RepoInfo{}, githubapp.ErrInstallationRequired
	}
	return p.Provider.FindRepo(ctx, ids, owner, name)
}

// A mirror whose new GitHub repository the app could not reach is left
// pending. Running it again checks again: still unreachable, it answers
// pending with the install URL; reachable, it completes the link and
// pushes. An org admin who did not start it (nor owns the repo) can
// finish it, another owner or name is refused, and a complete link
// refuses as before.
func TestMirrorExistingRepoToGitHubFinishesPendingLink(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, eve}, nil)
	wireOrgNamespace(t, srv, "acme", alice.ULID)
	if err := srv.orgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: eve.ULID, Role: registry.OrgRoleAdmin, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	mustCreateBareRepo(t, srv.cfg.RepoRoot, "acme", "app")
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID: repotest.ID("acme", "app"), Namespace: "acme", Name: "app", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	forge := repotest.Path(srv.cfg.RepoRoot, "acme", "app")
	tip := commitFile(t, forge, "", "m.txt", "m\n")
	mustUpdateRef(t, forge, "refs/heads/main", tip)

	ghRoot := t.TempDir()
	local, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	reachable := &atomic.Bool{}
	provider := selectedReposProvider{Provider: local, reachable: reachable}
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}
	srv.WithGitHubApp(provider, nil, testMirror(t, srv.cfg.RepoRoot, srv.repos, provider))

	status, out := postMirrorGitHub(t, ts.URL, "acme/app", aliceToken, `{}`)
	if status != http.StatusOK || !out.PendingInstall {
		t.Fatalf("first mirror = %d %+v; want 200 pending", status, out)
	}
	gh := filepath.Join(ghRoot, "acme", "app.git")
	if rec, _ := srv.repos.Get(context.Background(), "acme", "app"); rec.GitHubLink.Owner != "acme" || rec.GitHubLink.InstallationID != 0 {
		t.Fatalf("link = %+v; want acme/app waiting for the app", rec.GitHubLink)
	}

	// Still unreachable: pending again, with the install URL, as eve.
	status, out = postMirrorGitHub(t, ts.URL, "acme/app", eveToken, `{}`)
	if status != http.StatusOK || !out.PendingInstall {
		t.Fatalf("retry while unreachable = %d %+v; want 200 pending", status, out)
	}
	var raw map[string]any
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos/acme/app/mirror/github", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+eveToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(res.Body).Decode(&raw)
	res.Body.Close()
	if u, _ := raw["install_url"].(string); !strings.HasPrefix(u, "/github/install/start") {
		t.Errorf("pending answer install_url = %v; want the install start", raw["install_url"])
	}
	status, out = postMirrorGitHub(t, ts.URL, "acme/app", eveToken, `{"name":"other"}`)
	if status != http.StatusConflict || out.Error.Code != "github_link_exists" {
		t.Fatalf("another name while pending = %d %+v; want 409 github_link_exists", status, out.Error)
	}

	// The app reaches it now: eve, an org admin, finishes it.
	reachable.Store(true)
	status, out = postMirrorGitHub(t, ts.URL, "acme/app", eveToken, `{}`)
	if status != http.StatusOK || out.PendingInstall || !slices.Equal(out.Pushing, []string{"main"}) {
		t.Fatalf("retry once reachable = %d %+v; want 200 pushing main", status, out)
	}
	waitGitHubTip(t, gh, "refs/heads/main", tip)
	if rec, _ := srv.repos.Get(context.Background(), "acme", "app"); !rec.GitHubLink.Configured() || rec.GitHubLink.LastMirrorError != "" {
		t.Fatalf("link = %+v; want it complete", rec.GitHubLink)
	}
	status, out = postMirrorGitHub(t, ts.URL, "acme/app", eveToken, `{}`)
	if status != http.StatusConflict || out.Error.Code != "github_link_exists" {
		t.Fatalf("after finishing = %d %+v; want 409 github_link_exists", status, out.Error)
	}
}

// A pending link finishes only on the GitHub repository GitStack created:
// when the name now holds a repository with another id (deleted and
// recreated by someone else), the mirror is refused as gone and the link
// keeps waiting with the id it recorded.
func TestMirrorExistingRepoToGitHubRefusesARecreatedRepo(t *testing.T) {
	t.Parallel()
	ts, srv, _, _, _ := mirrorExistingFixture(t, nil)
	ctx := context.Background()
	if _, err := srv.ghAppProvider.CreateRepo(ctx, "", githubapp.CreateRepoRequest{Owner: "tester", Name: "app"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.SetGitHubLink(ctx, "tester", "app", registry.GitHubLink{Owner: "tester", Repo: "app", RepoID: 999999}); err != nil {
		t.Fatal(err)
	}
	status, out := postMirrorGitHub(t, ts, "tester/app", "test-token", `{}`)
	if status != http.StatusNotFound || out.Error.Code != "github_repo_not_found" {
		t.Fatalf("mirror onto a recreated repo = %d %+v; want 404 github_repo_not_found", status, out.Error)
	}
	rec, _ := srv.repos.Get(ctx, "tester", "app")
	if l := rec.GitHubLink; l.InstallationID != 0 || l.RepoID != 999999 {
		t.Fatalf("link = %+v; want it unchanged (installation 0, repo id 999999)", l)
	}
}

// The install-time reconcile skips a pending link whose repository name now
// holds another id, and still finishes one whose id matches.
func TestReconcileGitHubPendingLinksSkipsARecreatedRepo(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	ctx := context.Background()
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.CreateRepo(ctx, "", githubapp.CreateRepoRequest{Owner: "acme", Name: "old"}); err != nil {
		t.Fatal(err)
	}
	kept, err := provider.CreateRepo(ctx, "", githubapp.CreateRepoRequest{Owner: "acme", Name: "kept"})
	if err != nil {
		t.Fatal(err)
	}
	pending := func(name string, repoID int64) registry.Repo {
		return registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: alice.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate,
			GitHubLink: registry.GitHubLink{Owner: "acme", Repo: name, RepoID: repoID},
		}
	}
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice}, []registry.Repo{pending("old", 999999), pending("kept", kept.RepoID)})
	srv.cfg.GitHubApp = config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot}
	srv.WithGitHubApp(provider, nil, nil)

	srv.reconcileGitHubPendingLinks(ctx, &alice, 1)

	old, _ := srv.repos.Get(ctx, "alice", "old")
	if l := old.GitHubLink; l.InstallationID != 0 || l.RepoID != 999999 || l.MirrorEnabled {
		t.Fatalf("recreated repo link = %+v; want it unchanged", l)
	}
	got, _ := srv.repos.Get(ctx, "alice", "kept")
	if l := got.GitHubLink; l.InstallationID != 1 || l.RepoID != kept.RepoID || !l.MirrorEnabled {
		t.Fatalf("matching repo link = %+v; want it finished on installation 1", l)
	}
}
