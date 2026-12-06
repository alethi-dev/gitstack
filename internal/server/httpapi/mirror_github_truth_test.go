package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// deployBranchFixture is the reported setup: a mirrored repo whose
// "production" branch is only ever pushed to GitHub directly (a deploy
// script) and reaches GitStack through the inbound pull. It returns the
// server, the repo record, both bare repos, main's tip, and production's.
func deployBranchFixture(t *testing.T) (ts string, srv *Server, rec registry.Repo, forge, gh, mainTip, prod string) {
	t.Helper()
	server, s := newTestServer(t)
	mustCreateRepo(t, s, "tester", "app")
	forge = repotest.Path(s.cfg.RepoRoot, "tester", "app")
	mainTip = commitFile(t, forge, "", "m.txt", "m\n")
	mustUpdateRef(t, forge, "refs/heads/main", mainTip)

	ghRoot := t.TempDir()
	gh = filepath.Join(ghRoot, "tester", "app-gh.git")
	if err := os.MkdirAll(filepath.Dir(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=main", gh))
	must(t, newGitCmd(forge, "push", gh, "refs/heads/main:refs/heads/main"))
	prod = commitFile(t, gh, mainTip, "p.txt", "p\n")
	mustUpdateRef(t, gh, "refs/heads/production", prod)

	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.repos.SetGitHubLink(context.Background(), "tester", "app", registry.GitHubLink{
		Owner: "tester", Repo: "app-gh", RepoID: 9, InstallationID: 7, MirrorEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	s.WithGitHubApp(provider, nil, testMirror(t, s.cfg.RepoRoot, s.repos, provider))
	got, _ := s.repos.Get(context.Background(), "tester", "app")
	return server.URL, s, *got, forge, gh, mainTip, prod
}

type truthRow struct {
	Ref       string  `json:"ref"`
	SHA       string  `json:"sha"`
	Error     string  `json:"error"`
	ForgeSHA  string  `json:"forge_sha"`
	GitHubSHA *string `json:"github_sha"`
	Moved     bool    `json:"github_moved"`
}

func getMirrorStatus(t *testing.T, ts string) (map[string]truthRow, bool) {
	t.Helper()
	req, _ := http.NewRequest("GET", ts+"/api/v1/repos/tester/app/mirror/status?include_missing=1", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d; want 200", res.StatusCode)
	}
	var out struct {
		Refs          []truthRow `json:"refs"`
		GitHubChecked bool       `json:"github_checked"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	rows := map[string]truthRow{}
	for _, r := range out.Refs {
		rows[strings.TrimPrefix(r.Ref, "refs/heads/")] = r
	}
	return rows, out.GitHubChecked
}

type resyncResponse struct {
	Pushing []string `json:"pushing"`
	Skipped []struct {
		Branch    string `json:"branch"`
		GitHubSHA string `json:"github_sha"`
		ForgeSHA  string `json:"forge_sha"`
	} `json:"skipped"`
}

func postResync(t *testing.T, ts, body string) (int, resyncResponse) {
	t.Helper()
	req, _ := http.NewRequest("POST", ts+"/api/v1/repos/tester/app/mirror/retry", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out resyncResponse
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func ghTip(t *testing.T, gh, ref string) string {
	t.Helper()
	out, _ := newGitCmd(gh, "for-each-ref", "--format=%(objectname)", ref).Output()
	return strings.TrimSpace(string(out))
}

// The reported bug: a branch pushed to GitHub directly and pulled into
// GitStack read as "never pushed to the mirror", because mirror-status only
// knew gs's own push records. The pull now records that both sides agree,
// and every row carries GitHub's live tip.
func TestMirrorStatusDeployBranchPulledFromGitHub(t *testing.T) {
	t.Parallel()
	ts, srv, rec, _, _, mainTip, prod := deployBranchFixture(t)
	if _, err := srv.pullAllBranchesFromGitHub(context.Background(), &rec); err != nil {
		t.Fatalf("pull: %v", err)
	}
	rows, checked := getMirrorStatus(t, ts)
	if !checked {
		t.Fatal("github_checked = false; want the server to have read GitHub")
	}
	p := rows["production"]
	if p.SHA != prod || p.ForgeSHA != prod || p.GitHubSHA == nil || *p.GitHubSHA != prod || p.Moved {
		t.Errorf("production row = %+v; want sha, forge_sha and github_sha all %s", p, prod)
	}
	m := rows["main"]
	if m.SHA != mainTip || m.GitHubSHA == nil || *m.GitHubSHA != mainTip {
		t.Errorf("main row = %+v; want it recorded in sync at %s", m, mainTip)
	}
}

// After a rollback done on GitHub, mirror-status shows GitHub's real tip,
// a resync leaves the branch alone and says so, and naming it in force
// pushes it.
func TestResyncLeavesGitHubRollbackAlone(t *testing.T) {
	t.Parallel()
	ts, srv, rec, _, gh, mainTip, prod := deployBranchFixture(t)
	if _, err := srv.pullAllBranchesFromGitHub(context.Background(), &rec); err != nil {
		t.Fatalf("pull: %v", err)
	}
	// npm run rollback: production moves back to main's tip on GitHub. The
	// advance-only pull leaves GitStack's production where it was.
	mustUpdateRef(t, gh, "refs/heads/production", mainTip)
	if _, err := srv.pullAllBranchesFromGitHub(context.Background(), &rec); err != nil {
		t.Fatalf("pull: %v", err)
	}
	rows, _ := getMirrorStatus(t, ts)
	if p := rows["production"]; p.SHA != prod || p.ForgeSHA != prod || p.GitHubSHA == nil || *p.GitHubSHA != mainTip || !p.Moved {
		t.Fatalf("production row = %+v; want record %s, forge %s, github %s, moved", p, prod, prod, mainTip)
	}

	code, out := postResync(t, ts, "")
	if code != http.StatusAccepted {
		t.Fatalf("resync status = %d; want 202", code)
	}
	if len(out.Skipped) != 1 || out.Skipped[0].Branch != "production" ||
		out.Skipped[0].GitHubSHA != mainTip || out.Skipped[0].ForgeSHA != prod {
		t.Fatalf("skipped = %+v; want production (github %s, forge %s)", out.Skipped, mainTip, prod)
	}
	time.Sleep(200 * time.Millisecond) // let the background run finish
	if got := ghTip(t, gh, "refs/heads/production"); got != mainTip {
		t.Fatalf("resync moved the rolled-back branch to %s", got)
	}

	code, out = postResync(t, ts, `{"force":["production"]}`)
	if code != http.StatusAccepted || len(out.Skipped) != 0 || strings.Join(out.Pushing, ",") != "production" {
		t.Fatalf("forced resync = %d %+v; want 202 pushing production", code, out)
	}
	for deadline := time.Now().Add(10 * time.Second); ghTip(t, gh, "refs/heads/production") != prod; {
		if time.Now().After(deadline) {
			t.Fatalf("forced resync never moved GitHub production to %s", prod)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// When GitHub can't be read, mirror-status says so (github_checked false,
// no github_sha) and a resync refuses instead of overwriting blind.
func TestMirrorGitHubUnreadable(t *testing.T) {
	t.Parallel()
	ts, _, _, _, gh, _, _ := deployBranchFixture(t)
	if err := os.RemoveAll(gh); err != nil {
		t.Fatal(err)
	}
	rows, checked := getMirrorStatus(t, ts)
	if checked {
		t.Fatal("github_checked = true with GitHub unreachable")
	}
	for b, r := range rows {
		if r.GitHubSHA != nil {
			t.Errorf("%s row carries github_sha %q with GitHub unreadable", b, *r.GitHubSHA)
		}
	}
	if code, _ := postResync(t, ts, ""); code != http.StatusBadGateway {
		t.Fatalf("resync status = %d; want 502 (refuse when GitHub can't be read)", code)
	}
}

// failingProvider is a GitHub App provider that can't mint mirror
// credentials, as when the App's access was revoked.
type failingProvider struct{ githubapp.Provider }

func (failingProvider) RemoteURL(context.Context, registry.GitHubLink) (string, error) {
	return "", errors.New("installation suspended")
}

// A resync that can't get credentials for the mirror says so with its own
// code (not "try again shortly"), so the CLI can tell it from a transient
// read failure and from a gateway 502 during a deploy.
func TestResyncCredentialFailure(t *testing.T) {
	t.Parallel()
	ts, srv, _, _, _, _, _ := deployBranchFixture(t)
	failing := failingProvider{srv.ghAppProvider}
	srv.ghAppProvider = failing
	srv.mirror = testMirror(t, srv.cfg.RepoRoot, srv.repos, failing)
	req, _ := http.NewRequest("POST", ts+"/api/v1/repos/tester/app/mirror/retry", strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != http.StatusBadGateway || body.Error.Code != "github_credentials" {
		t.Fatalf("resync = %d %q; want 502 github_credentials", res.StatusCode, body.Error.Code)
	}
}

// gs repo pull-github --force after a rollback on GitHub: GitStack's branch
// follows GitHub back, and the pull records the two sides in sync, so
// mirror-status reads it as matching (not moved) afterwards.
func TestForcedPullAfterRollbackReadsInSync(t *testing.T) {
	t.Parallel()
	ts, srv, rec, forge, gh, mainTip, _ := deployBranchFixture(t)
	if _, err := srv.pullAllBranchesFromGitHub(context.Background(), &rec); err != nil {
		t.Fatalf("pull: %v", err)
	}
	mustUpdateRef(t, gh, "refs/heads/production", mainTip)

	req, _ := http.NewRequest("POST", ts+"/api/v1/repos/tester/app/pull", strings.NewReader(`{"force":["production"]}`))
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("pull status = %d; want 200", res.StatusCode)
	}
	if got := ghTip(t, forge, "refs/heads/production"); got != mainTip {
		t.Fatalf("GitStack production = %s; want GitHub's %s", got, mainTip)
	}
	rows, _ := getMirrorStatus(t, ts)
	if p := rows["production"]; p.SHA != mainTip || p.ForgeSHA != mainTip || p.GitHubSHA == nil || *p.GitHubSHA != mainTip || p.Moved {
		t.Fatalf("production row = %+v; want in sync at %s", p, mainTip)
	}
}

// production is GitHub-managed: after a rollback on GitHub the next
// reconcile moves GitStack's production back with it, mirror-status says
// managed, a resync leaves it (and refuses --force), and a push to it on
// GitHub reaches GitStack through the webhook fast path, backwards too.
func TestGitHubManagedProductionFollowsGitHub(t *testing.T) {
	t.Parallel()
	ts, srv, rec, forge, gh, mainTip, prod := deployBranchFixture(t)
	withPolicy := commitFile(t, forge, mainTip, ".gitstack/policy.toml", "[mirror]\ngithub_managed = [\"production\"]\n")
	mustUpdateRef(t, forge, "refs/heads/main", withPolicy)
	must(t, newGitCmd(forge, "push", gh, "refs/heads/main:refs/heads/main"))
	ctx := context.Background()
	if _, err := srv.pullAllBranchesFromGitHub(ctx, &rec); err != nil {
		t.Fatalf("pull: %v", err)
	}
	if got := ghTip(t, forge, "refs/heads/production"); got != prod {
		t.Fatalf("GitStack production = %s; want %s", got, prod)
	}

	// Rollback on GitHub: the reconcile follows it back.
	mustUpdateRef(t, gh, "refs/heads/production", mainTip)
	if _, err := srv.pullAllBranchesFromGitHub(ctx, &rec); err != nil {
		t.Fatalf("pull: %v", err)
	}
	if got := ghTip(t, forge, "refs/heads/production"); got != mainTip {
		t.Fatalf("after reconcile GitStack production = %s; want GitHub's rolled-back %s", got, mainTip)
	}

	rows, _ := getMirrorStatus(t, ts)
	var managed struct {
		Refs []struct {
			Ref     string `json:"ref"`
			Managed bool   `json:"managed"`
		} `json:"refs"`
	}
	req, _ := http.NewRequest("GET", ts+"/api/v1/repos/tester/app/mirror/status?include_missing=1", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(res.Body).Decode(&managed)
	res.Body.Close()
	for _, r := range managed.Refs {
		if want := r.Ref == "refs/heads/production"; r.Managed != want {
			t.Errorf("%s managed = %v; want %v", r.Ref, r.Managed, want)
		}
	}
	if p := rows["production"]; p.GitHubSHA == nil || *p.GitHubSHA != mainTip {
		t.Errorf("production row = %+v; want GitHub's %s", p, mainTip)
	}

	code, out := postResync(t, ts, "")
	if code != http.StatusAccepted || len(out.Skipped) != 0 {
		t.Fatalf("resync = %d %+v", code, out)
	}
	if code, _ := postResync(t, ts, `{"force":["production"]}`); code != http.StatusBadRequest {
		t.Fatalf("forced resync of a managed branch = %d; want 400", code)
	}

	// A push on GitHub (back to prod) arrives through the webhook fast path.
	mustUpdateRef(t, gh, "refs/heads/production", prod)
	srv.syncBranchFromGitHub(ctx, "tester", "app", "refs/heads/production")
	if got := ghTip(t, forge, "refs/heads/production"); got != prod {
		t.Fatalf("after webhook GitStack production = %s; want %s", got, prod)
	}
	time.Sleep(200 * time.Millisecond)
	if got := ghTip(t, gh, "refs/heads/production"); got != prod {
		t.Fatalf("GitHub production changed to %s", got)
	}
}

// A commit made on GitHub that changes an owner-controlled .gitstack file
// never reaches GitStack's default branch on its own: the webhook fast path,
// the reconcile pull, and a plain repair pull all hold main. A repo owner's
// pull with accept_owner_files takes it.
func TestPullHoldsOwnerFileChangesOnDefaultBranch(t *testing.T) {
	t.Parallel()
	ts, srv, rec, forge, gh, mainTip, _ := deployBranchFixture(t)
	weakened := commitFile(t, gh, mainTip, ".gitstack/policy.star", "def review(r):\n    return []\n")
	mustUpdateRef(t, gh, "refs/heads/main", weakened)

	srv.syncBranchFromGitHub(context.Background(), "tester", "app", "refs/heads/main")
	if _, err := srv.pullAllBranchesFromGitHub(context.Background(), &rec); err != nil {
		t.Fatalf("reconcile pull: %v", err)
	}
	if got := ghTip(t, forge, "refs/heads/main"); got != mainTip {
		t.Fatalf("automatic pulls moved main to %s; want held at %s", got, mainTip)
	}

	pull := func(body string) (int, string) {
		req, _ := http.NewRequest("POST", ts+"/api/v1/repos/tester/app/pull", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	if code, body := pull(`{}`); code != 200 || !strings.Contains(body, `"action":"held-owner-files"`) {
		t.Fatalf("plain pull = %d %s; want 200 with main held-owner-files", code, body)
	}
	if got := ghTip(t, forge, "refs/heads/main"); got != mainTip {
		t.Fatalf("plain pull moved main to %s; want held", got)
	}
	if code, body := pull(`{"accept_owner_files":true}`); code != 200 || !strings.Contains(body, `"action":"pull-ff"`) {
		t.Fatalf("owner accept = %d %s; want 200 with main pull-ff", code, body)
	}
	if got := ghTip(t, forge, "refs/heads/main"); got != weakened {
		t.Fatalf("owner accept left main at %s; want %s", got, weakened)
	}
}
