package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestGitHubProviderJWTShape(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev", PrivateKey: string(pemBody),
	})
	if err != nil {
		t.Fatal(err)
	}
	gh := p.(*gitHubProvider)
	jwt, err := gh.jwt(time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt parts = %d; want 3", len(parts))
	}
	var header map[string]string
	rawHeader, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if err := json.Unmarshal(rawHeader, &header); err != nil {
		t.Fatal(err)
	}
	if header["alg"] != "RS256" {
		t.Errorf("alg = %q; want RS256", header["alg"])
	}
	var payload map[string]any
	rawPayload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["iss"].(float64) != 123 {
		t.Errorf("iss = %v; want 123", payload["iss"])
	}
}

func TestGitHubProviderInstallURLUsesAppSlug(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev", SetupURL: "https://example.test/github/install/callback",
		PrivateKey: string(pemBody),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.InstallURL("state 1")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://github.com/apps/gitstack-dev/installations/new?state=state+1"
	if got != want {
		t.Errorf("InstallURL = %q; want %q", got, want)
	}
}

func TestGitHubProviderFindRepoRetriesAfterInstallPropagation(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	var tokenCalls atomic.Int32
	var repoCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			n := tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"token":"token-%d","expires_at":"2026-06-05T19:00:00Z"}`, n)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/alice/site":
			n := repoCalls.Add(1)
			if n == 1 {
				http.NotFound(w, r)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer token-2" {
				t.Errorf("Authorization = %q; want refreshed token", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": 99,
				"name": "site",
				"default_branch": "trunk",
				"private": true,
				"owner": {"login": "alice"}
			}`))
		default:
			t.Fatalf("unexpected GitHub API request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer ts.Close()
	oldDelay := findRepoRetryDelay
	findRepoRetryDelay = time.Millisecond
	defer func() { findRepoRetryDelay = oldDelay }()
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev",
		PrivateKey: string(pemBody), APIBaseURL: ts.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := p.FindRepo(context.Background(), []int64{42}, "alice", "site")
	if err != nil {
		t.Fatal(err)
	}
	if info.Owner != "alice" || info.Name != "site" || info.DefaultBranch != "trunk" {
		t.Errorf("RepoInfo = %+v", info)
	}
	if !strings.Contains(info.CloneURL, "x-access-token:token-3@") {
		t.Errorf("CloneURL does not use repo-scoped token: %q", info.CloneURL)
	}
	if info.Visibility != registry.VisibilityPrivate {
		t.Errorf("Visibility = %q; want private", info.Visibility)
	}
	if tokenCalls.Load() != 3 || repoCalls.Load() != 2 {
		t.Errorf("calls token=%d repo=%d; want 3/2", tokenCalls.Load(), repoCalls.Load())
	}
}

func TestGitHubProviderFindRepoRejectsRepoOutsideInstallation(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	var tokenCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			n := tokenCalls.Add(1)
			if n%2 == 0 {
				http.Error(w, `{"message":"Repository access blocked"}`, http.StatusUnprocessableEntity)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"token":"broad-%d","expires_at":"2026-06-05T19:00:00Z"}`, n)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/alice/public-site":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": 100,
				"name": "public-site",
				"default_branch": "main",
				"private": false,
				"owner": {"login": "alice"}
			}`))
		default:
			t.Fatalf("unexpected GitHub API request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer ts.Close()
	oldDelay := findRepoRetryDelay
	findRepoRetryDelay = time.Millisecond
	defer func() { findRepoRetryDelay = oldDelay }()
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev",
		PrivateKey: string(pemBody), APIBaseURL: ts.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.FindRepo(context.Background(), []int64{42}, "alice", "public-site")
	if !errors.Is(err, ErrInstallationRequired) {
		t.Fatalf("FindRepo err = %v; want ErrInstallationRequired", err)
	}
}

func TestGitHubProviderFindRepoDiscoversRepoInstallationWhenUserStateWasReset(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	var tokenCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/alice/site/installation":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":42}`))
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			n := tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"token":"token-%d","expires_at":"2026-06-05T19:00:00Z"}`, n)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/alice/site":
			if got := r.Header.Get("Authorization"); got != "Bearer token-1" {
				t.Errorf("Authorization = %q; want broad installation token", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": 99,
				"name": "site",
				"default_branch": "main",
				"private": false,
				"owner": {"login": "alice"}
			}`))
		default:
			t.Fatalf("unexpected GitHub API request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer ts.Close()
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev",
		PrivateKey: string(pemBody), APIBaseURL: ts.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := p.FindRepo(context.Background(), nil, "alice", "site")
	if err != nil {
		t.Fatal(err)
	}
	if info.InstallationID != 42 || info.RepoID != 99 || info.Name != "site" {
		t.Errorf("RepoInfo = %+v", info)
	}
	if !strings.Contains(info.CloneURL, "x-access-token:token-2@") {
		t.Errorf("CloneURL does not use repo-scoped token: %q", info.CloneURL)
	}
}

func TestGitHubProviderCreateRepoSurfacesForbiddenBody(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":1,"login":"alice"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/user/repos":
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		default:
			t.Fatalf("unexpected GitHub API request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer ts.Close()
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev",
		PrivateKey: string(pemBody), APIBaseURL: ts.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.CreateRepo(context.Background(), "user-token", CreateRepoRequest{
		Owner: "alice", Name: "site", Visibility: registry.VisibilityPrivate,
	})
	if errors.Is(err, ErrUserAuthorizationRequired) {
		t.Fatalf("CreateRepo err = %v; want surfaced forbidden response", err)
	}
	if err == nil || !strings.Contains(err.Error(), "status 403") || !strings.Contains(err.Error(), "Resource not accessible") {
		t.Fatalf("CreateRepo err = %v; want forbidden response details", err)
	}
}

// TestRepoInfoFromGitHubJSONParsesSize: GitHub's repo API reports size in
// kibibytes as the "size" field; repoInfoFromGitHubJSON must carry it into
// RepoInfo.SizeKB so the import handler can refuse an oversized repo before
// cloning it (#197). A response with no "size" field (older fixtures, or a
// GitHub API omitting it) must leave SizeKB at its zero value rather than
// erroring.
func TestRepoInfoFromGitHubJSONParsesSize(t *testing.T) {
	info, err := repoInfoFromGitHubJSON([]byte(`{
		"id": 99, "name": "site", "default_branch": "main",
		"private": true, "size": 2048,
		"owner": {"login": "alice"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if info.SizeKB != 2048 {
		t.Errorf("SizeKB = %d; want 2048", info.SizeKB)
	}

	info, err = repoInfoFromGitHubJSON([]byte(`{
		"id": 100, "name": "site2", "default_branch": "main",
		"private": false, "owner": {"login": "alice"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if info.SizeKB != 0 {
		t.Errorf("SizeKB with no size field = %d; want 0", info.SizeKB)
	}
}

func TestLocalProviderFindRepoAndRemoteURL(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "dev", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "", "init", "--bare", "--initial-branch=trunk", bare)
	mustGit(t, "", "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/trunk")

	p := &localProvider{root: root}
	info, err := p.FindRepo(context.Background(), nil, "dev", "upstream")
	if err != nil {
		t.Fatal(err)
	}
	if info.DefaultBranch != "trunk" {
		t.Errorf("DefaultBranch = %q; want trunk", info.DefaultBranch)
	}
	if info.CloneURL != bare {
		t.Errorf("CloneURL = %q; want %q", info.CloneURL, bare)
	}
	remote, err := p.RemoteURL(context.Background(), registry.GitHubLink{
		Owner: "dev", Repo: "upstream", InstallationID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if remote != bare {
		t.Errorf("RemoteURL = %q; want %q", remote, bare)
	}
}

func TestMirrorOnlyBranchRefs(t *testing.T) {
	if !IsBranchUpdate("refs/heads/main") {
		t.Fatal("refs/heads/main should mirror")
	}
	for _, ref := range []string{"refs/gitstack/branches/x/manifest", "refs/tags/v1", "refs/heads/"} {
		if IsBranchUpdate(ref) {
			t.Errorf("%s should not mirror", ref)
		}
	}
}

func TestMirrorPushesBranchToLocalRemote(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "gitstack.git")
	target := filepath.Join(root, "dev", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "", "init", "--bare", "--initial-branch=main", source)
	mustGit(t, "", "init", "--bare", "--initial-branch=main", target)
	commit := commitEmpty(t, source, "feature commit")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", commit)

	store := registry.NewSQLiteStore(dbtest.Open(t))
	rec := registry.Repo{
		ID:        repotest.ID("dev", "repo"),
		Namespace: "dev", Name: "repo", OwnerULID: "01J000000000000000000000A0",
		CreatedAt: "2026-06-04T00:00:00Z", Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{
			Owner: "dev", Repo: "upstream", InstallationID: 1, MirrorEnabled: true,
		},
	}
	if err := store.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	m := &Mirror{Git: newTestGit(source, &localProvider{root: filepath.Join(root)}, store), Repos: store}
	tickets := m.EnqueueRepo(context.Background(), rec, []RefUpdate{{New: commit, Ref: "refs/heads/feature"}})
	if len(tickets) != 1 {
		t.Fatalf("Enqueue returned %d tickets; want 1", len(tickets))
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, done := tickets[0].Wait(waitCtx)
	if !done {
		t.Fatal("mirror push did not complete in time")
	}
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != commit {
		t.Errorf("mirrored tip = %s; want %s", got, commit)
	}
	fresh, _ := store.Get(waitCtx, "dev", "repo")
	if fresh.GitHubLink.LastMirrorRef != "refs/heads/feature" || fresh.GitHubLink.LastMirrorError != "" {
		t.Errorf("mirror status = %+v", fresh.GitHubLink)
	}
}

func commitEmpty(t *testing.T, bare, msg string) string {
	t.Helper()
	tree := strings.TrimSpace(gitCapture(t, bare, "mktree"))
	return strings.TrimSpace(gitCapture(t, bare, "commit-tree", tree, "-m", msg))
}

// testGitIdentity keeps commit-creating git calls hermetic: CI runners have no
// global git identity, and auto-detection fails on their hostnames.
var testGitIdentity = []string{
	"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
	"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
}

func gitCapture(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"--git-dir", bare}, args...)
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = append(cmd.Environ(), testGitIdentity...)
	if strings.Join(args, " ") == "mktree" {
		cmd.Stdin = strings.NewReader("")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", cmdArgs, err, out)
	}
	return string(out)
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(cmd.Environ(), testGitIdentity...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestGitHubProviderListIssues(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/issues", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"number":7,"id":1001,"title":"Bug","body":"x","state":"open",
			 "user":{"login":"octocat","avatar_url":"https://a/u"},
			 "labels":[{"name":"bug","color":"d73a4a"}],"comments":2,
			 "html_url":"https://github.com/acme/site/issues/7",
			 "created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"},
			{"number":8,"id":1002,"title":"PR","state":"open","pull_request":{"url":"x"},
			 "html_url":"https://github.com/acme/site/pull/8",
			 "created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"}
		]`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev",
		PrivateKey: string(pemBody), APIBaseURL: ts.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	issues, err := p.ListIssues(context.Background(), link, "")
	if err != nil {
		t.Fatalf("ListIssues: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("expected PRs filtered out, got %d issues", len(issues))
	}
	if issues[0].Number != 7 || issues[0].Labels[0] != (GitHubLabel{Name: "bug", Color: "d73a4a"}) || issues[0].CommentsCount != 2 {
		t.Fatalf("unexpected issue: %+v", issues[0])
	}
}

// newTestGHProvider builds a github-mode provider pointed at baseURL for httptest.
func newTestGHProvider(t *testing.T, baseURL string) *gitHubProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pemBody := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	p, err := newGitHubProvider(config.GitHubAppConfig{
		Mode: "github", AppID: 123, Slug: "gitstack-dev",
		PrivateKey: string(pemBody), APIBaseURL: baseURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p.(*gitHubProvider)
}

func TestGitHubProviderListPullRequests(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/pulls", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"number":12,"id":9001,"title":"Add widget","state":"open","draft":false,
			 "user":{"login":"octocat","id":583231,"avatar_url":"https://a/u"},
			 "head":{"ref":"feature/widget","sha":"abc123","repo":{"full_name":"fork/site"}},
			 "base":{"ref":"main","sha":"def456"},
			 "html_url":"https://github.com/acme/site/pull/12",
			 "created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"}
		]`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	prs, err := p.ListPullRequests(context.Background(), link, "")
	if err != nil {
		t.Fatalf("ListPullRequests: %v", err)
	}
	if len(prs) != 1 || prs[0].Number != 12 || prs[0].HeadSHA != "abc123" || prs[0].HeadRepoFullName != "fork/site" {
		t.Fatalf("unexpected pr: %+v", prs)
	}
	if prs[0].HeadRef != "feature/widget" || prs[0].BaseRef != "main" || prs[0].BaseSHA != "def456" {
		t.Fatalf("unexpected pr refs: %+v", prs[0])
	}
	if prs[0].AuthorLogin != "octocat" || prs[0].AuthorID != 583231 {
		t.Fatalf("unexpected pr author: %q %d", prs[0].AuthorLogin, prs[0].AuthorID)
	}
}

func TestGitHubProviderRecordsRateLimitSnapshot(t *testing.T) {
	// No response seen yet: the zero snapshot must report unknown, not
	// exhausted, so a proactive-backoff caller can tell them apart.
	p0 := newTestGHProvider(t, "http://127.0.0.1:0")
	if snap := p0.RateLimitSnapshot(0); snap.Seen {
		t.Fatalf("fresh provider snapshot Seen = true; want false: %+v", snap)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/pulls", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4173")
		w.Header().Set("X-RateLimit-Reset", "4102444800") // 2100-01-01T00:00:00Z
		_, _ = w.Write([]byte(`[]`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	if _, err := p.ListPullRequests(context.Background(), link, ""); err != nil {
		t.Fatalf("ListPullRequests: %v", err)
	}
	// The request context carried installation 9 (threaded through pagedGet), so
	// the reading is filed under that installation's bucket.
	snap := p.RateLimitSnapshot(9)
	if !snap.Seen {
		t.Fatalf("snapshot Seen = false after a response; want true: %+v", snap)
	}
	if snap.Remaining != 4173 || snap.Limit != 5000 {
		t.Fatalf("snapshot budget = remaining %d / limit %d; want 4173 / 5000", snap.Remaining, snap.Limit)
	}
	if got := snap.Reset.Unix(); got != 4102444800 {
		t.Fatalf("snapshot Reset unix = %d; want 4102444800", got)
	}
	// The aggregate (installation 0) reports the lowest live bucket, which here
	// is the only one recorded.
	if agg := p.RateLimitSnapshot(0); agg.Remaining != 4173 {
		t.Fatalf("aggregate remaining = %d; want lowest live budget 4173", agg.Remaining)
	}
}

// TestGitHubProviderWriteUpdatesInstallationBucket proves an installation-token
// write (empty actingToken) threads its installationID onto the request so its
// fresh X-RateLimit-Remaining updates the installation bucket reconcile's defer
// gates on, while a user-token write (non-empty actingToken) spends the USER's
// bucket and must leave the installation bucket untouched.
func TestGitHubProviderWriteUpdatesInstallationBucket(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		// The installation token bills the installation bucket (321 remaining);
		// a user token bills the user's own bucket (999) that must never leak in.
		remaining := "999"
		if r.Header.Get("Authorization") == "Bearer itok" {
			remaining = "321"
		}
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", remaining)
		w.Header().Set("X-RateLimit-Reset", "4102444800") // 2100-01-01T00:00:00Z
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":1,"body":"hi","user":{"login":"gitstack-dev"},"html_url":"https://x","created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T01:00:00Z"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}

	// Installation-token write: empty actingToken, so writeToken tags the context
	// with installation 9 and the fresh 321 updates that bucket.
	if _, err := p.CreateIssueComment(context.Background(), link, 7, "hi", ""); err != nil {
		t.Fatalf("CreateIssueComment(installation): %v", err)
	}
	if snap := p.RateLimitSnapshot(9); !snap.Seen || snap.Remaining != 321 {
		t.Fatalf("after installation write, snapshot = %+v; want Seen, remaining 321", snap)
	}

	// User-token write: non-empty actingToken, so the context stays untagged and
	// the 999 reading is dropped by observeRateLimit -- installation 9 unchanged.
	if _, err := p.CreateIssueComment(context.Background(), link, 7, "hi", "user-tok"); err != nil {
		t.Fatalf("CreateIssueComment(user): %v", err)
	}
	if snap := p.RateLimitSnapshot(9); snap.Remaining != 321 {
		t.Fatalf("after user write, snapshot remaining = %d; want 321 (user reading must not touch the installation bucket)", snap.Remaining)
	}
}

// rlHeader builds a response header set for the rate-limit observer tests.
func rlHeader(m map[string]string) http.Header {
	h := http.Header{}
	for k, v := range m {
		h.Set(k, v)
	}
	return h
}

// TestGitHubProviderTracksRateLimitByInstallation proves buckets are per
// installation and the aggregate reports the most-pressured (fraction-lowest)
// live bucket, not the one with the fewest absolute requests left.
func TestGitHubProviderTracksRateLimitByInstallation(t *testing.T) {
	p := &gitHubProvider{}
	reset := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	p.observeRateLimit(rlHeader(map[string]string{
		"X-RateLimit-Limit": "5000", "X-RateLimit-Remaining": "250", "X-RateLimit-Reset": reset,
	}), 9)
	p.observeRateLimit(rlHeader(map[string]string{
		"X-RateLimit-Limit": "1000", "X-RateLimit-Remaining": "200", "X-RateLimit-Reset": reset,
	}), 10)

	if got := p.RateLimitSnapshot(9); !got.Seen || got.Remaining != 250 || got.Limit != 5000 {
		t.Fatalf("installation 9 snapshot = %+v; want remaining 250 / limit 5000", got)
	}
	if got := p.RateLimitSnapshot(10); !got.Seen || got.Remaining != 200 {
		t.Fatalf("installation 10 snapshot = %+v; want remaining 200", got)
	}
	// Installation 9 holds 5% of its ceiling; installation 10 holds 20%. The
	// aggregate must surface installation 9 despite 10 having fewer absolute
	// requests left.
	if got := p.RateLimitSnapshot(0); got.Remaining != 250 {
		t.Fatalf("aggregate remaining = %d; want fraction-lowest live bucket 250", got.Remaining)
	}
}

// TestGitHubProviderSecondaryRateLimitOverrides proves a live app-wide 429
// cooldown (Retry-After, no primary headers) overrides every installation
// bucket and the aggregate.
func TestGitHubProviderSecondaryRateLimitOverrides(t *testing.T) {
	p := &gitHubProvider{}
	reset := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	p.observeRateLimit(rlHeader(map[string]string{
		"X-RateLimit-Limit": "5000", "X-RateLimit-Remaining": "4000", "X-RateLimit-Reset": reset,
	}), 9)
	before := time.Now().Add(29 * time.Second)
	p.observeRateLimit(rlHeader(map[string]string{"Retry-After": "30"}), 9)

	if got := p.RateLimitSnapshot(9); !got.Seen || got.Remaining != 0 || got.Reset.Before(before) {
		t.Fatalf("installation snapshot during cooldown = %+v; want the secondary override (remaining 0)", got)
	}
	if got := p.RateLimitSnapshot(0); got.Remaining != 0 {
		t.Fatalf("aggregate during cooldown = %+v; want the secondary override", got)
	}
}

// TestGitHubProviderIgnoresUntaggedPrimaryBudget proves an installationID of 0
// on a primary response (an app/user bucket) never enters the reconcile gate.
func TestGitHubProviderIgnoresUntaggedPrimaryBudget(t *testing.T) {
	p := &gitHubProvider{}
	reset := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	p.observeRateLimit(rlHeader(map[string]string{
		"X-RateLimit-Limit": "5000", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset,
	}), 0)
	if got := p.RateLimitSnapshot(0); got.Seen {
		t.Fatalf("untagged app/user budget entered the snapshot: %+v", got)
	}
}

func TestGitHubProviderMergePR(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/pulls/12/merge", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Fatalf("merge method = %s; want PUT", r.Method)
		}
		var body struct {
			MergeMethod   string `json:"merge_method"`
			CommitTitle   string `json:"commit_title"`
			CommitMessage string `json:"commit_message"`
			SHA           string `json:"sha"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.SHA != "headsha" {
			t.Fatalf("sha = %q; want the head the caller judged, headsha", body.SHA)
		}
		if body.MergeMethod != "squash" {
			t.Fatalf("merge_method = %q; want squash", body.MergeMethod)
		}
		if body.CommitTitle != "Custom title" || body.CommitMessage != "Custom body" {
			t.Fatalf("commit fields = %q / %q; want Custom title / Custom body", body.CommitTitle, body.CommitMessage)
		}
		_, _ = w.Write([]byte(`{"sha":"mergedsha","merged":true,"message":"Pull Request successfully merged"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	sha, err := p.MergePR(context.Background(), link, 12, "headsha", "squash", "Custom title", "Custom body", "")
	if err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	if sha != "mergedsha" {
		t.Fatalf("MergePR sha = %q; want mergedsha", sha)
	}
}

func TestGitHubProviderMergePRSurfacesConflictBody(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/pulls/12/merge", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Merge already in progress"}`, http.StatusMethodNotAllowed)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	_, err := p.MergePR(context.Background(), link, 12, "", "merge", "", "", "")
	if err == nil || !strings.Contains(err.Error(), "status 405") || !strings.Contains(err.Error(), "Merge already in progress") {
		t.Fatalf("MergePR err = %v; want surfaced 405 body", err)
	}
}

// GitHub answers 409 when the pull request's head is no longer the sha the
// merge named: ErrPRHeadMoved, so the caller can say the PR moved.
func TestGitHubProviderMergePRHeadMoved(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/pulls/12/merge", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Head branch was modified. Review and try the merge again."}`, http.StatusConflict)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	_, err := p.MergePR(context.Background(), link, 12, "headsha", "squash", "", "", "")
	if !errors.Is(err, ErrPRHeadMoved) {
		t.Fatalf("MergePR err = %v; want ErrPRHeadMoved", err)
	}
}

func TestGitHubProviderListPRReviewComments(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/repos/acme/site/pulls/12/comments", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"id":555,"pull_request_review_id":777,"in_reply_to_id":0,"body":"nit",
			 "user":{"login":"octocat","avatar_url":"https://a/u"},
			 "path":"main.go","line":42,"side":"RIGHT","commit_id":"abc123",
			 "diff_hunk":"@@ -1 +1 @@","html_url":"https://github.com/acme/site/pull/12#discussion_r555",
			 "created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T02:00:00Z"}
		]`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	comments, err := p.ListPRReviewComments(context.Background(), link, 12)
	if err != nil {
		t.Fatalf("ListPRReviewComments: %v", err)
	}
	if len(comments) != 1 {
		t.Fatalf("expected 1 comment, got %d", len(comments))
	}
	c := comments[0]
	if c.ID != 555 || c.ReviewID != 777 || c.Path != "main.go" || c.Line != 42 || c.Side != "RIGHT" || c.CommitSHA != "abc123" {
		t.Fatalf("unexpected review comment: %+v", c)
	}
}

func TestGitHubProviderCreatePRReviewCommentReply(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	var gotPath, gotBody string
	mux.HandleFunc("/repos/acme/site/pulls/12/comments/555/replies", func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":901,"pull_request_review_id":777,"in_reply_to_id":555,
			"body":"on it","user":{"login":"gitstack[bot]","avatar_url":"https://a/u"},
			"path":"main.go","line":42,"side":"RIGHT","commit_id":"abc123",
			"html_url":"https://github.com/acme/site/pull/12#discussion_r901",
			"created_at":"2026-06-15T01:00:00Z","updated_at":"2026-06-15T01:00:00Z"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	c, err := p.CreatePRReviewCommentReply(context.Background(), link, 12, 555, "on it", "")
	if err != nil {
		t.Fatalf("CreatePRReviewCommentReply: %v", err)
	}
	if gotPath != "/repos/acme/site/pulls/12/comments/555/replies" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"body":"on it"`) {
		t.Fatalf("body = %q", gotBody)
	}
	if c.ID != 901 || c.InReplyToID != 555 || c.Path != "main.go" || c.Line != 42 {
		t.Fatalf("decoded comment wrong: %+v", c)
	}
}

func TestGitHubProviderCreatePRReviewComment(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	var gotPath, gotBody string
	mux.HandleFunc("/repos/acme/site/pulls/12/comments", func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":902,"pull_request_review_id":0,"in_reply_to_id":0,
			"body":"first comment","user":{"login":"gitstack[bot]","avatar_url":"https://a/u"},
			"path":"main.go","line":7,"side":"RIGHT","commit_id":"abc123",
			"html_url":"https://github.com/acme/site/pull/12#discussion_r902",
			"created_at":"2026-06-15T01:00:00Z","updated_at":"2026-06-15T01:00:00Z"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	c, err := p.CreatePRReviewComment(context.Background(), link, 12, "first comment", "abc123", "main.go", 7, "RIGHT", "")
	if err != nil {
		t.Fatalf("CreatePRReviewComment: %v", err)
	}
	if gotPath != "/repos/acme/site/pulls/12/comments" {
		t.Fatalf("path = %q", gotPath)
	}
	for _, want := range []string{`"commit_id":"abc123"`, `"path":"main.go"`, `"line":7`, `"side":"RIGHT"`} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("body %q missing %q", gotBody, want)
		}
	}
	if c.ID != 902 || c.Line != 7 || c.Side != "RIGHT" {
		t.Fatalf("decoded comment wrong: %+v", c)
	}
}
