package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// newFetchTokenServer is a git server with two private repos, tester/demo
// and tester/other, a device token for their owner ("test-token") and a
// fetch token of a CI integration on each.
func newFetchTokenServer(t *testing.T) (ts *httptest.Server, demoToken, otherToken string) {
	t.Helper()
	ctx := context.Background()
	root := repocachetest.Root(t)
	for _, name := range []string{"demo", "other"} {
		if err := repotest.CreateWithOptions(root, "tester", name, repo.CreateOptions{Seed: true}); err != nil {
			t.Fatal(err)
		}
	}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	if err := us.Add(ctx, users.User{ULID: uid, Handle: "tester", CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	ints := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	tokens := map[string]string{}
	for _, name := range []string{"demo", "other"} {
		if err := rps.Create(ctx, registry.Repo{ID: repotest.ID("tester", name), Namespace: "tester", Name: name, OwnerULID: uid,
			CreatedAt: "2026-11-22T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatal(err)
		}
		in, err := ints.Create(ctx, integrations.Integration{RepoID: repotest.ID("tester", name), Kind: "buildkite", Job: integrations.JobCI, RemoteID: "acme/" + name})
		if err != nil {
			t.Fatal(err)
		}
		if tokens[name], _, err = ints.NewToken(ctx, in.ID, integrations.TokenFetch, uid, integrations.TokenSpec{}); err != nil {
			t.Fatal(err)
		}
	}
	ds := devices.NewPostgresStore(sqlDB)
	devULID, _ := ulid.New()
	if err := ds.Create(ctx, devices.Device{ULID: devULID, UserULID: uid, Name: "d", TokenHash: auth.HashToken("test-token"), CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	s, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: root}, "test-token", us, rps, sessions.NewStore(nil), ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.WithIntegrations(ints)
	s.WithCIConnectors(connect.Registry{"buildkite": buildkite.CI{}})
	ts = httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, tokens["demo"], tokens["other"]
}

func credURL(ts *httptest.Server, pw, repoName string) string {
	return strings.Replace(ts.URL, "http://", "http://ci:"+pw+"@", 1) + "/tester/" + repoName + ".git"
}

func TestFetchTokenClonesItsRepoOnly(t *testing.T) {
	t.Parallel()
	ts, demo, other := newFetchTokenServer(t)
	work := t.TempDir()
	if out, err := exec.Command("git", "clone", credURL(ts, demo, "demo"), filepath.Join(work, "demo")).CombinedOutput(); err != nil {
		t.Fatalf("clone with the fetch token: %v\n%s", err, out)
	}
	// Any commit by its id, as a CI agent fetches the one it builds.
	head, err := exec.Command("git", "-C", filepath.Join(work, "demo"), "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	fetch := exec.Command("git", "-C", filepath.Join(work, "demo"), "fetch", "origin", strings.TrimSpace(string(head)))
	if out, err := fetch.CombinedOutput(); err != nil {
		t.Fatalf("fetch by commit id: %v\n%s", err, out)
	}
	// Another repo's token reads nothing here.
	if out, err := exec.Command("git", "clone", credURL(ts, other, "demo"), filepath.Join(work, "wrong")).CombinedOutput(); err == nil {
		t.Fatalf("clone with another repo's fetch token succeeded:\n%s", out)
	}
	// A fetch token never pushes.
	cwd := filepath.Join(work, "demo")
	for _, args := range [][]string{
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "--allow-empty", "-m", "x"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", cwd}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if out, err := exec.Command("git", "-C", cwd, "push", "origin", "HEAD:refs/heads/ci-push").CombinedOutput(); err == nil {
		t.Fatalf("push with a fetch token succeeded:\n%s", out)
	}
}

func TestFetchTokenRefusedOutsideGitFetch(t *testing.T) {
	t.Parallel()
	ts, demo, _ := newFetchTokenServer(t)
	for _, tc := range []struct {
		method, path string
	}{
		{"GET", "/api/v1/repos/tester/demo"},
		{"GET", "/tester/demo.git/info/refs?service=git-receive-pack"},
		{"POST", "/tester/demo.git/git-receive-pack"},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, nil)
		req.SetBasicAuth("ci", demo)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s with a fetch token = %d, want 401", tc.method, tc.path, res.StatusCode)
		}
	}
	req, _ := http.NewRequest("GET", ts.URL+"/tester/demo.git/info/refs?service=git-upload-pack", nil)
	req.SetBasicAuth("ci", integrations.TokenPrefix+"not-a-real-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("unknown fetch token = %d, want 401", res.StatusCode)
	}
}

// A token makes a tag over the API only with the tags scope, and reaches
// receive-pack only with tags or branches; nowhere else on the API.
func TestTokenScopesOnTheAPI(t *testing.T) {
	t.Parallel()
	ts, demo, other := newFetchTokenServer(t)
	call := func(method, path, token, body string) int {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	basic := func(path, token string) int {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.SetBasicAuth("ci", token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	work := t.TempDir()
	url := strings.Replace(ts.URL, "http://", "http://gs:test-token@", 1) + "/tester/demo.git"
	if out, err := exec.Command("git", "clone", "-q", url, filepath.Join(work, "c")).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	head, _ := exec.Command("git", "-C", filepath.Join(work, "c"), "rev-parse", "HEAD").Output()
	tagBody := `{"tag":"v9","sha":"` + strings.TrimSpace(string(head)) + `"}`

	// Any of the repo's tokens reads a commit's checks, and only its own
	// repo's.
	checksPath := "/repos/tester/demo/commits/" + strings.TrimSpace(string(head)) + "/checks"
	if got := call("GET", "/api/v1"+checksPath, demo, ""); got != 200 {
		t.Fatalf("a fetch token reading its repo's commit checks = %d, want 200", got)
	}
	if got := call("GET", "/api/v1"+checksPath, other, ""); got != 401 {
		t.Fatalf("another repo's token reading the checks = %d, want 401", got)
	}
	if got := call("GET", "/api/v1/repos/tester/demo/commits/"+strings.Repeat("ab", 20)+"/checks", demo, ""); got != 404 {
		t.Fatalf("checks of a commit the repo lacks = %d, want 404", got)
	}
	if got := call("POST", "/api/v1/repos/tester/demo/tags", demo, tagBody); got != 403 {
		t.Fatalf("a fetch-only token making a tag = %d, want 403", got)
	}
	if got := basic("/tester/demo.git/info/refs?service=git-receive-pack", demo); got != 401 {
		t.Fatalf("a fetch-only token at receive-pack = %d, want 401", got)
	}
	// The owner gives the token the tags scope.
	status, body := ownerNewToken(t, ts.URL, `{"scopes":["tags"]}`)
	if status != 200 {
		t.Fatalf("new token = %d %s", status, body)
	}
	var tok struct {
		FetchToken string `json:"fetch_token"`
	}
	_ = json.Unmarshal([]byte(body), &tok)
	if got := call("POST", "/api/v1/repos/tester/demo/tags", tok.FetchToken, tagBody); got != 201 {
		t.Fatalf("a tags token making a tag = %d, want 201", got)
	}
	if got := basic("/tester/demo.git/info/refs?service=git-receive-pack", tok.FetchToken); got != 200 {
		t.Fatalf("a tags token at receive-pack = %d, want 200", got)
	}
	for _, path := range []string{"/api/v1/repos/tester/demo/reviews", "/api/v1/repos/tester/demo"} {
		if got := call("GET", path, tok.FetchToken, ""); got != 401 {
			t.Errorf("GET %s with a token = %d, want 401", path, got)
		}
	}
}

// ownerNewToken asks for a new token of tester/demo's integration as its
// owner, with body's scopes.
func ownerNewToken(t *testing.T, base, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/api/v1/repos/tester/demo/integrations", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Integrations []struct {
			ID string `json:"id"`
		} `json:"integrations"`
	}
	_ = json.NewDecoder(res.Body).Decode(&list)
	res.Body.Close()
	if len(list.Integrations) != 1 {
		t.Fatalf("integrations = %+v", list)
	}
	req, _ = http.NewRequest("POST", base+"/api/v1/repos/tester/demo/integrations/"+list.Integrations[0].ID+"/fetch_token", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// The git and integration route checks judge the path chi routes on, in
// full: a git route is /{ns}/{name}.git/ and its endpoint, never a suffix,
// and an encoded slash that would put the path on another route is no git
// or integration route.
func TestTokenRouteClassifiers(t *testing.T) {
	for _, tc := range []struct {
		method, path       string
		fetch, push, integ bool
	}{
		{"GET", "/alice/demo.git/info/refs?service=git-upload-pack", true, false, false},
		{"POST", "/alice/demo.git/git-upload-pack", true, false, false},
		{"GET", "/alice/demo.git/info/refs?service=git-receive-pack", false, true, false},
		{"POST", "/alice/demo.git/git-receive-pack", false, true, false},
		{"POST", "/alice/demo.git/info/refs", false, false, false},
		{"GET", "/alice/demo.git/git-upload-pack", false, false, false},
		{"GET", "/api/v1/admin/feedback/x.git%2Finfo%2Frefs?service=git-upload-pack", false, false, false},
		{"POST", "/api/v1/admin/feedback/x.git%2Fgit-upload-pack", false, false, false},
		{"POST", "/api/v1/admin/x.git/git-upload-pack", false, false, false},
		{"POST", "/alice/demo.git%2Fgit-receive-pack", false, false, false},
		{"POST", "/api/v1/repos/alice/demo/tags", false, false, true},
		{"POST", "/api/v1/repos/alice%2Fx/demo/tags", false, false, false},
		{"POST", "/api/v1%2Frepos/alice/demo/tags", false, false, false},
	} {
		r := httptest.NewRequest(tc.method, "http://x"+tc.path, nil)
		if got := isGitFetchRequest(r); got != tc.fetch {
			t.Errorf("%s %s: fetch = %v, want %v", tc.method, tc.path, got, tc.fetch)
		}
		if got := isGitPushRequest(r); got != tc.push {
			t.Errorf("%s %s: push = %v, want %v", tc.method, tc.path, got, tc.push)
		}
		if got := isIntegrationAPIRequest(r); got != tc.integ {
			t.Errorf("%s %s: integration API = %v, want %v", tc.method, tc.path, got, tc.integ)
		}
	}
}
