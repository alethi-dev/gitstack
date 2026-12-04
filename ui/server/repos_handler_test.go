package server_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// randID returns a base64url session identifier with 32 bytes of entropy,
// matching the format minted by the real /login handler. Tests need a
// non-empty opaque string; we don't depend on its shape elsewhere.
func randID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func TestHandleRepos_RedirectsAuthedUserToNamespace(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	u := users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/dashboard", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /dashboard: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status: %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/alice" {
		t.Fatalf("Location = %q; want /alice", loc)
	}
}

func TestHandleNamespace_RendersListedRepos(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	u := users.User{
		ULID:            uid,
		Handle:          "alice",
		DisplayName:     "Alice",
		CreatedAt:       "2026-05-22T00:00:00Z",
		GitHubAvatarURL: "https://avatars.githubusercontent.com/u/1?v=4",
	}
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bobID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        bobID,
		Handle:      "bob",
		DisplayName: "Bob",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add bob: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	testutil.MustRegisterRepo(t, opts, "alice", "api", uid)
	testutil.MustRegisterRepo(t, opts, "bob", "infra", bobID)

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice?view=repos", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`<title>Repos · gitstack</title>`,
		`@alice`,
		`id="dashboard-repos"`,
		`data-dashboard-repo="alice/site"`,
		`href="/alice/site"`,
		`data-dashboard-repo="alice/api"`,
		`2 repositories`,
		`<meta name="csrf-token"`,
		`csrf-fixture-token`,
		`data-nav-sign-out`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	} // The namespace header draws the synced avatar image.
	htmltest.Parse(t, html).Assert(`img[src="https://avatars.githubusercontent.com/u/1?v=4"][alt="alice"]`)

	if strings.Contains(html, `bob/infra`) {
		t.Errorf("response includes repo not owned by alice\nbody:\n%s", html)
	}
}

// The owner's dashboard links to the import page instead of carrying the
// import form; the form (still the org home's import popover) keeps its
// markup there.
func TestHandleNamespace_RendersGitHubImportFormForOwner(t *testing.T) {
	t.Parallel()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	u := users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	get := func(path string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status: %d", path, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	dash := get("/alice?view=repos")
	if !strings.Contains(dash, `id="github-import-link"`) || !strings.Contains(dash, `href="/-/import/github"`) {
		t.Errorf("dashboard does not link the import page\nbody:\n%s", dash)
	}
	if strings.Contains(dash, `id="github-import-card"`) || strings.Contains(dash, `name="github_repo"`) {
		t.Errorf("dashboard still carries the import form")
	}

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", CreatedByULID: uid, CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", uid, "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	html := get("/acme")
	for _, want := range []string{
		`id="github-import-card"`,
		`hx-post="/acme/import/github"`,
		`hx-indicator="#github-import-spinner"`,
		`id="github-import-spinner"`,
		`data-waiting-install="false"`,
		`data-open-install="false"`,
		`data-imported="false"`,
		`name="github_repo"`,
		`placeholder="owner/repo"`,
		`href="/github/install/start?next=%2Facme" hx-boost="false"`,
		// The popup orchestration is the external github-cards.js, referenced
		// from inside the card so htmx re-executes it on every card swap.
		`<script src="` + ui.AssetURL("github-cards.js") + `" data-gs-github-card="import"></script>`,
		`<link rel="icon" type="image/svg+xml" href="/favicon.svg">`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
	importStart := strings.Index(html, `id="github-import-card"`)
	if importStart < 0 {
		t.Fatalf("import card missing\nbody:\n%s", html)
	}
	importHTML := html[importStart:]
	if importEnd := strings.Index(importHTML, `id="github-create-card"`); importEnd >= 0 {
		importHTML = importHTML[:importEnd]
	}
	for _, unwanted := range []string{
		`name="name"`,
		`name="visibility"`,
	} {
		if strings.Contains(importHTML, unwanted) {
			t.Errorf("import card includes removed override field %q\nbody:\n%s", unwanted, importHTML)
		}
	}
}

func TestHandleNamespace_GitHubImportLocalProvider(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "alice", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "git", "init", "--bare", "--initial-branch=trunk", upstream)
	seed := seedBareGitRepo(t, upstream)
	// Refs a writer on the source could have pushed ahead of the import. A
	// review meta ref among them would otherwise be read as a live review
	// once the mirror clone is served (#253); only heads and tags may
	// survive the import.
	for _, ref := range []string{
		"refs/gitstack/reviews/R1/meta", "refs/pull/1/head", "refs/remotes/origin/trunk", "refs/tags/v1",
	} {
		mustGit(t, "git", "--git-dir", upstream, "update-ref", ref, seed)
	}

	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		GitHubLogin: "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{
		"github_repo": {"alice/upstream"},
	}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /alice/import/github: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`id="github-import-card"`,
		`data-popover`,
		`data-imported="true"`,
		`id="dashboard-repos"`,
		`data-dashboard-repo="alice/upstream"`,
		`id="dashboard-repo-count" hx-swap-oob="true">1 repository</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
	if got := resp.Header.Get("HX-Redirect"); got != "" {
		t.Fatalf("HX-Redirect = %q; want empty", got)
	}
	rec, ok := opts.Repos.Get(req.Context(), "alice", "upstream")
	if !ok {
		t.Fatal("imported repo missing from registry")
	}
	if rec.DefaultBranch != "trunk" {
		t.Errorf("DefaultBranch = %q; want trunk", rec.DefaultBranch)
	}
	if rec.Visibility != registry.VisibilityPrivate {
		t.Errorf("Visibility = %q; want private", rec.Visibility)
	}
	if rec.GitHubLink.Owner != "alice" || rec.GitHubLink.Repo != "upstream" || !rec.GitHubLink.MirrorEnabled {
		t.Errorf("GitHubLink = %+v", rec.GitHubLink)
	}
	freshUser, ok := opts.Users.ByULID(req.Context(), uid)
	if !ok {
		t.Fatal("user missing after import")
	}
	if !testContainsInt64(freshUser.GitHubInstallations, rec.GitHubLink.InstallationID) {
		t.Errorf("GitHubInstallations = %v; want %d", freshUser.GitHubInstallations, rec.GitHubLink.InstallationID)
	}
	bare := testutil.RepoPath(t, opts, "alice", "upstream")
	importedTip := strings.TrimSpace(mustGitOutput(t, "git", "--git-dir", bare, "rev-parse", "refs/heads/trunk"))
	if importedTip != seed {
		t.Errorf("imported tip = %s; want %s", importedTip, seed)
	}
	gotRefs := strings.TrimSpace(mustGitOutput(t, "git", "--git-dir", bare, "for-each-ref", "--format=%(refname)"))
	if want := "refs/heads/trunk\nrefs/tags/v1"; gotRefs != want {
		t.Errorf("imported refs = %q; want %q (foreign refs must not survive import)", gotRefs, want)
	}
}

func TestHandleNamespace_GitHubImportOtherOwnerNotFound(t *testing.T) {
	t.Parallel()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		GitHubID:    1,
		GitHubLogin: "alice", // a GitHub signup; one with no GitHub connects first
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{"github_repo": {"dev/upstream"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /alice/import/github: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if !strings.Contains(html, "GitStack can&#39;t reach dev/upstream on GitHub.") {
		t.Errorf("response missing not-found error\nbody:\n%s", html)
	}
}

func TestHandleNamespace_GitHubImportRedirectsToInstallWhenRepoUnauthorized(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = installRequiredProvider{}
	})

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		GitHubID:    1,
		GitHubLogin: "alice", // a GitHub signup; one with no GitHub connects first
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{"github_repo": {"alice/upstream"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /alice/import/github: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("HX-Redirect"); got != "" {
		t.Fatalf("HX-Redirect = %q; want empty", got)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`In the GitHub tab, select this repository and click Save. GitStack will retry here when GitHub redirects back.`,
		`data-waiting-install="true"`,
		`data-open-install="true"`,
		`data-imported="false"`,
		`name="github_auth_wait" value="1"`,
		`value="alice/upstream"`,
		// The swapped-in card must carry the external orchestration script so
		// htmx re-executes it and the fresh waiting/open state gets acted on.
		`<script src="` + ui.AssetURL("github-cards.js") + `" data-gs-github-card="import"></script>`,
		`href="/github/install/start?notify_opener=1&amp;next=%2Falice" target="_blank" rel="noopener" hx-boost="false"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
}

func TestHandleNamespace_GitHubImportChecksRemovedInstallationBeforeOwner(t *testing.T) {
	t.Parallel()
	provider := &removedInstallationProvider{}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "github"
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:                uid,
		Handle:              "alice",
		DisplayName:         "Alice",
		GitHubLogin:         "alice",
		GitHubInstallations: []int64{42},
		CreatedAt:           "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{"github_repo": {"bob/upstream"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /alice/import/github: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if provider.verified != 42 {
		t.Fatalf("verified installation = %d; want 42", provider.verified)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{
		`In the GitHub tab, select this repository and click Save. GitStack will retry here when GitHub redirects back.`,
		`data-waiting-install="true"`,
		`data-open-install="true"`,
		`value="bob/upstream"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(html, "owned by your GitHub account") {
		t.Errorf("response showed owner mismatch before install check\nbody:\n%s", html)
	}
}

// TestHandleRepos_AnonymousRedirectsToMarketing proves /dashboard has no page
// of its own for an anonymous caller and hands off to the homepage. It used
// to render a random sample of the server's public repos under a fake
// @guest namespace.
//
// The hop cannot bounce back here: handleRoot only redirects a signed-in
// viewer, so an anonymous / is served the homepage (TestRoot_AnonymousHomepage).
func TestHandleRepos_AnonymousRedirectsToMarketing(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(hs.URL + "/dashboard")
	if err != nil {
		t.Fatalf("GET /dashboard: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status: %d; want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("Location = %q; want /", loc)
	}
}

type installRequiredProvider struct{}

func (installRequiredProvider) InstallURL(string) (string, error)  { return "", nil }
func (installRequiredProvider) UserAuthURL(string) (string, error) { return "", nil }
func (installRequiredProvider) VerifyInstallation(context.Context, int64) error {
	return nil
}
func (installRequiredProvider) ExchangeUserCode(context.Context, string) (githubapp.UserToken, error) {
	return githubapp.UserToken{AccessToken: "user-token"}, nil
}
func (installRequiredProvider) RefreshUserToken(context.Context, string) (githubapp.UserToken, error) {
	return githubapp.UserToken{AccessToken: "user-token"}, nil
}
func (installRequiredProvider) AuthenticatedUser(context.Context, string) (githubapp.UserAccount, error) {
	return githubapp.UserAccount{}, githubapp.ErrNoUserAccount
}
func (installRequiredProvider) UserEmails(context.Context, string) ([]githubapp.UserEmail, error) {
	return nil, githubapp.ErrNoUserAccount
}
func (installRequiredProvider) CreateRepo(context.Context, string, githubapp.CreateRepoRequest) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{}, githubapp.ErrRepoAlreadyExists
}
func (installRequiredProvider) FindRepo(context.Context, []int64, string, string) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{}, githubapp.ErrInstallationRequired
}
func (installRequiredProvider) ListUserInstallations(context.Context, string) ([]githubapp.UserInstallation, error) {
	return nil, nil
}

func (installRequiredProvider) OwnerInstallation(context.Context, string, string) (githubapp.UserInstallation, error) {
	return githubapp.UserInstallation{}, githubapp.ErrInstallationRequired
}

func (installRequiredProvider) ListUserOrgs(context.Context, string) ([]githubapp.UserOrg, error) {
	return nil, nil
}
func (installRequiredProvider) ListInstallationRepos(context.Context, string, int64) ([]githubapp.InstallationRepo, error) {
	return nil, nil
}
func (installRequiredProvider) ConfirmOrgMembership(context.Context, string, string) (githubapp.OrgMembership, error) {
	return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
}
func (installRequiredProvider) OrgInstallation(context.Context, int64) (githubapp.OrgInstallation, error) {
	return githubapp.OrgInstallation{}, githubapp.ErrInstallationRequired
}
func (installRequiredProvider) OrgRoster(context.Context, int64, string) (githubapp.OrgRoster, error) {
	return githubapp.OrgRoster{}, githubapp.ErrInstallationRequired
}

// UserRepo answers as GitHub does for a public repository the app is not
// installed on: the user can see it (and here administers it), and the
// installation read that follows is the one that fails.
func (installRequiredProvider) UserRepo(_ context.Context, _, owner, name string) (githubapp.UserRepo, error) {
	return githubapp.UserRepo{Owner: owner, Name: name, RepoID: 1, Permissions: githubapp.RepoPermissions{Admin: true}}, nil
}
func (installRequiredProvider) RemoteURL(context.Context, registry.GitHubLink) (string, error) {
	return "", githubapp.ErrInstallationRequired
}
func (installRequiredProvider) ForgetInstallation(int64)                     {}
func (installRequiredProvider) ForgetBranchProtection(int64, string, string) {}
func (installRequiredProvider) BranchProtection(context.Context, registry.GitHubLink, string) (githubapp.BranchProtection, error) {
	return githubapp.BranchProtection{}, nil
}
func (installRequiredProvider) PeekBranchProtection(registry.GitHubLink, string) (githubapp.BranchProtection, bool) {
	return githubapp.BranchProtection{}, false
}
func (installRequiredProvider) RateLimitSnapshot(int64) githubapp.RateLimit {
	return githubapp.RateLimit{}
}
func (installRequiredProvider) RepoStats(context.Context, registry.GitHubLink) (githubapp.RepoStats, error) {
	return githubapp.RepoStats{}, nil
}
func (installRequiredProvider) ListIssues(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubIssue, error) {
	return nil, nil
}
func (installRequiredProvider) ListChecksForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (installRequiredProvider) ListStatusesForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (installRequiredProvider) CreateIssueComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (installRequiredProvider) CreateIssue(context.Context, registry.GitHubLink, string, string, []string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}

func (installRequiredProvider) SetIssueState(context.Context, registry.GitHubLink, int, string, string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}
func (installRequiredProvider) ListPullRequests(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubPullRequest, error) {
	return nil, nil
}
func (installRequiredProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReview, error) {
	return nil, nil
}
func (installRequiredProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReviewComment, error) {
	return nil, nil
}
func (installRequiredProvider) CreatePRComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (installRequiredProvider) MergePR(context.Context, registry.GitHubLink, int, string, string, string, string, string) (string, error) {
	return "", nil
}
func (installRequiredProvider) ClosePR(context.Context, registry.GitHubLink, int, string) (githubapp.GitHubPullRequest, error) {
	return githubapp.GitHubPullRequest{}, nil
}
func (installRequiredProvider) CreatePRReviewCommentReply(context.Context, registry.GitHubLink, int, int64, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (installRequiredProvider) CreatePRReviewComment(context.Context, registry.GitHubLink, int, string, string, string, int, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (installRequiredProvider) CreatePRReview(context.Context, registry.GitHubLink, int, githubapp.PRReviewInput, string) (githubapp.GitHubPRReview, error) {
	return githubapp.GitHubPRReview{}, nil
}

type removedInstallationProvider struct {
	verified int64
}

func (p *removedInstallationProvider) InstallURL(string) (string, error)  { return "", nil }
func (p *removedInstallationProvider) UserAuthURL(string) (string, error) { return "", nil }
func (p *removedInstallationProvider) VerifyInstallation(_ context.Context, installationID int64) error {
	p.verified = installationID
	return githubapp.ErrInstallationRequired
}
func (*removedInstallationProvider) ExchangeUserCode(context.Context, string) (githubapp.UserToken, error) {
	return githubapp.UserToken{AccessToken: "user-token"}, nil
}
func (*removedInstallationProvider) RefreshUserToken(context.Context, string) (githubapp.UserToken, error) {
	return githubapp.UserToken{AccessToken: "user-token"}, nil
}
func (*removedInstallationProvider) AuthenticatedUser(context.Context, string) (githubapp.UserAccount, error) {
	return githubapp.UserAccount{}, githubapp.ErrNoUserAccount
}
func (*removedInstallationProvider) UserEmails(context.Context, string) ([]githubapp.UserEmail, error) {
	return nil, githubapp.ErrNoUserAccount
}
func (*removedInstallationProvider) CreateRepo(context.Context, string, githubapp.CreateRepoRequest) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{}, githubapp.ErrRepoAlreadyExists
}
func (*removedInstallationProvider) FindRepo(context.Context, []int64, string, string) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{}, githubapp.ErrInstallationRequired
}
func (*removedInstallationProvider) ListUserInstallations(context.Context, string) ([]githubapp.UserInstallation, error) {
	return nil, nil
}
func (*removedInstallationProvider) OwnerInstallation(context.Context, string, string) (githubapp.UserInstallation, error) {
	return githubapp.UserInstallation{}, githubapp.ErrInstallationRequired
}

func (*removedInstallationProvider) ListUserOrgs(context.Context, string) ([]githubapp.UserOrg, error) {
	return nil, nil
}
func (*removedInstallationProvider) ListInstallationRepos(context.Context, string, int64) ([]githubapp.InstallationRepo, error) {
	return nil, nil
}
func (*removedInstallationProvider) ConfirmOrgMembership(context.Context, string, string) (githubapp.OrgMembership, error) {
	return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
}
func (*removedInstallationProvider) OrgInstallation(context.Context, int64) (githubapp.OrgInstallation, error) {
	return githubapp.OrgInstallation{}, githubapp.ErrInstallationRequired
}
func (*removedInstallationProvider) OrgRoster(context.Context, int64, string) (githubapp.OrgRoster, error) {
	return githubapp.OrgRoster{}, githubapp.ErrInstallationRequired
}
func (*removedInstallationProvider) UserRepo(context.Context, string, string, string) (githubapp.UserRepo, error) {
	return githubapp.UserRepo{}, githubapp.ErrRepoNotFound
}
func (*removedInstallationProvider) ForgetInstallation(int64)                     {}
func (*removedInstallationProvider) ForgetBranchProtection(int64, string, string) {}
func (*removedInstallationProvider) BranchProtection(context.Context, registry.GitHubLink, string) (githubapp.BranchProtection, error) {
	return githubapp.BranchProtection{}, nil
}
func (*removedInstallationProvider) PeekBranchProtection(registry.GitHubLink, string) (githubapp.BranchProtection, bool) {
	return githubapp.BranchProtection{}, false
}
func (*removedInstallationProvider) RateLimitSnapshot(int64) githubapp.RateLimit {
	return githubapp.RateLimit{}
}
func (*removedInstallationProvider) RepoStats(context.Context, registry.GitHubLink) (githubapp.RepoStats, error) {
	return githubapp.RepoStats{}, nil
}
func (*removedInstallationProvider) RemoteURL(context.Context, registry.GitHubLink) (string, error) {
	return "", githubapp.ErrInstallationRequired
}
func (*removedInstallationProvider) ListIssues(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubIssue, error) {
	return nil, nil
}
func (*removedInstallationProvider) ListChecksForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (*removedInstallationProvider) ListStatusesForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (*removedInstallationProvider) CreateIssueComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (*removedInstallationProvider) CreateIssue(context.Context, registry.GitHubLink, string, string, []string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}

func (*removedInstallationProvider) SetIssueState(context.Context, registry.GitHubLink, int, string, string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}
func (*removedInstallationProvider) ListPullRequests(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubPullRequest, error) {
	return nil, nil
}
func (*removedInstallationProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReview, error) {
	return nil, nil
}
func (*removedInstallationProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReviewComment, error) {
	return nil, nil
}
func (*removedInstallationProvider) CreatePRComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (*removedInstallationProvider) MergePR(context.Context, registry.GitHubLink, int, string, string, string, string, string) (string, error) {
	return "", nil
}
func (*removedInstallationProvider) ClosePR(context.Context, registry.GitHubLink, int, string) (githubapp.GitHubPullRequest, error) {
	return githubapp.GitHubPullRequest{}, nil
}
func (*removedInstallationProvider) CreatePRReviewCommentReply(context.Context, registry.GitHubLink, int, int64, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (*removedInstallationProvider) CreatePRReviewComment(context.Context, registry.GitHubLink, int, string, string, string, int, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (*removedInstallationProvider) CreatePRReview(context.Context, registry.GitHubLink, int, githubapp.PRReviewInput, string) (githubapp.GitHubPRReview, error) {
	return githubapp.GitHubPRReview{}, nil
}

func TestHandleNamespace_GitHubImportOrgRepoSucceeds(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "alethi-dev", "gitstack.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "git", "init", "--bare", "--initial-branch=trunk", upstream)
	seedBareGitRepo(t, upstream)

	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		// Local mode: the org import confirms membership with the user's
		// token, which local mode stands in for.
		opts.GitHubAppMode = "local"
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:                uid,
		Handle:              "alice",
		DisplayName:         "Alice",
		GitHubID:            1,
		GitHubLogin:         "alice", // connected; an installation alone connects first
		CreatedAt:           "2026-05-22T00:00:00Z",
		GitHubInstallations: []int64{1},
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{
		"github_repo": {"alethi-dev/gitstack"},
	}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /alice/import/github: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if !strings.Contains(html, `data-imported="true"`) {
		t.Errorf("response missing data-imported=true\nbody:\n%s", html)
	}
	// The htmx success response must refresh the dashboard table OOB so the
	// org repo is discoverable from alice's home without a hard reload: the
	// table spans her org namespaces, with a scope tab for the new org.
	for _, want := range []string{
		`hx-swap-oob="true"`,
		`data-dashboard-repo="alethi-dev/gitstack"`,
		`data-dashboard-scope="alethi-dev"`,
		// The refreshed import form must keep posting to alice's import
		// endpoint, not the org's (which would 404).
		`hx-post="/alice/import/github"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("import success response missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(html, `hx-post="/alethi-dev/import/github"`) {
		t.Errorf("import form action leaked to the org namespace\nbody:\n%s", html)
	}

	rec, ok := opts.Repos.Get(req.Context(), "alethi-dev", "gitstack")
	if !ok {
		t.Fatal("imported org repo missing from registry")
	}
	if rec.OwnerULID != uid {
		t.Errorf("OwnerULID = %q; want %q (alice)", rec.OwnerULID, uid)
	}
	if rec.GitHubLink.Owner != "alethi-dev" {
		t.Errorf("GitHubLink.Owner = %q; want alethi-dev", rec.GitHubLink.Owner)
	}

	orgNS, nsOK := opts.OrgNamespaces.ByHandle(req.Context(), "alethi-dev")
	if !nsOK {
		t.Fatal("org namespace alethi-dev not created")
	}
	if orgNS.InstallationID != 1 {
		t.Errorf("OrgNamespace.InstallationID = %d; want 1", orgNS.InstallationID)
	}
	if orgNS.CreatedByULID != uid {
		t.Errorf("OrgNamespace.CreatedByULID = %q; want %q (alice)", orgNS.CreatedByULID, uid)
	}
	// EnsureOrg must seed the importer as owner, and the post-import
	// installation sync must not downgrade that row to plain member.
	member, memberOK := opts.OrgMembers.Get(req.Context(), "alethi-dev", uid)
	if !memberOK {
		t.Fatal("importer should have been seeded as an org member")
	}
	if member.Role != registry.OrgRoleOwner {
		t.Errorf("importer role = %q; want %q", member.Role, registry.OrgRoleOwner)
	}
}

func TestHandleNamespace_GitHubImportOrgRepoRejectsNonMember(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "acme", "widget.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "git", "init", "--bare", "--initial-branch=trunk", upstream)
	seedBareGitRepo(t, upstream)

	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
	})

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		GitHubID:    1,
		GitHubLogin: "alice", // a GitHub signup; one with no GitHub connects first
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
		// GitHubInstallations intentionally empty: alice is not a member
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	form := url.Values{
		"github_repo": {"acme/widget"},
	}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/alice/import/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /alice/import/github: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	if !strings.Contains(html, "You are not a member of this GitHub organization.") {
		t.Errorf("response missing membership error\nbody:\n%s", html)
	}

	if _, ok := opts.Repos.Get(req.Context(), "acme", "widget"); ok {
		t.Error("repo should not have been created for non-member")
	}
	if _, ok := opts.OrgNamespaces.ByHandle(req.Context(), "acme"); ok {
		t.Error("org namespace should not have been created for non-member")
	}
	// Regression: a rejected non-member import must NOT persist the org's
	// installation id to the caller (otherwise the next installation refresh
	// would sync a member row for a non-member via SyncOrgMemberships).
	fresh, ok := opts.Users.ByULID(req.Context(), uid)
	if !ok {
		t.Fatal("user missing after import attempt")
	}
	if len(fresh.GitHubInstallations) != 0 {
		t.Errorf("non-member install list poisoned by rejected import: %v", fresh.GitHubInstallations)
	}
}

func TestHandleNamespace_OrgNamespaceRenders(t *testing.T) {
	t.Parallel()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppProvider = provider
	})

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle:         "alethi-dev",
		GitHubOwner:    "alethi-dev",
		DisplayName:    "alethi-dev",
		InstallationID: 42,
		CreatedByULID:  "x",
		CreatedAt:      "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:                uid,
		Handle:              "alice",
		DisplayName:         "Alice",
		CreatedAt:           "2026-05-22T00:00:00Z",
		GitHubInstallations: []int64{42},
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	// Register a public repo under the org namespace.
	testutil.MustRegisterRepo(t, opts, "alethi-dev", "gitstack", uid)
	if err := opts.Repos.SetVisibility(context.Background(), "alethi-dev", "gitstack", registry.VisibilityPublic); err != nil {
		t.Fatalf("Repos.SetVisibility: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alethi-dev", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alethi-dev: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)

	for _, want := range []string{
		`>@alethi-dev</span>`,
		`data-org-badge>Organization</span>`,
		`id="dashboard-repo-count">1 repository</span>`,
		"/github/app/user/start?next=",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
}

func TestHandleNamespace_OrgPrivateRepoHiddenFromNonMember(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle:         "alethi-dev",
		GitHubOwner:    "alethi-dev",
		DisplayName:    "alethi-dev",
		InstallationID: 42,
		CreatedByULID:  "x",
		CreatedAt:      "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}

	ownerID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      ownerID,
		Handle:    "org-admin",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add org-admin: %v", err)
	}

	// Register a PRIVATE org repo.
	testutil.MustRegisterRepo(t, opts, "alethi-dev", "secret", ownerID)
	if err := opts.Repos.SetGitHubLink(context.Background(), "alethi-dev", "secret", registry.GitHubLink{
		Owner:          "alethi-dev",
		Repo:           "secret",
		InstallationID: 42,
	}); err != nil {
		t.Fatalf("Repos.SetGitHubLink: %v", err)
	}
	// Visibility remains private (default from MustRegisterRepo).

	// Non-member: logged in but no org membership row.
	nonMemberID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:      nonMemberID,
		Handle:    "bob",
		CreatedAt: "2026-05-22T00:00:00Z",
		// no org_members row for bob
	}); err != nil {
		t.Fatalf("Users.Add bob: %v", err)
	}
	nonMemberSID := randID(t)
	opts.Sessions.Put(context.Background(), nonMemberSID, sessions.Session{
		UserULID:  nonMemberID,
		CSRFToken: "csrf-token-bob",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alethi-dev", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: nonMemberSID})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alethi-dev (non-member): %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("non-member: status %d: %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "secret") {
		t.Errorf("non-member can see private org repo 'secret'\nbody:\n%s", body)
	}

	// Member: logged in with a stored org membership row (the only grant —
	// the transitional installation fallback is gone).
	memberID, _ := ulid.New()
	if err := opts.Users.Add(req.Context(), users.User{
		ULID:      memberID,
		Handle:    "carol",
		CreatedAt: "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add carol: %v", err)
	}
	if err := opts.OrgMembers.Upsert(req.Context(), registry.OrgMember{
		OrgHandle: "alethi-dev", UserULID: memberID,
		Role: registry.OrgRoleMember, CreatedAt: "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgMembers.Upsert carol: %v", err)
	}
	memberSID := randID(t)
	opts.Sessions.Put(req.Context(), memberSID, sessions.Session{
		UserULID:  memberID,
		CSRFToken: "csrf-token-carol",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req2, _ := http.NewRequest(http.MethodGet, hs.URL+"/alethi-dev?view=repos", nil)
	req2.AddCookie(&http.Cookie{Name: "gs_session", Value: memberSID})
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("GET /alethi-dev (member): %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp2.Body)
		t.Fatalf("member: status %d: %s", resp2.StatusCode, body)
	}
	body2, _ := io.ReadAll(resp2.Body)
	if !strings.Contains(string(body2), "secret") {
		t.Errorf("member cannot see private org repo 'secret'\nbody:\n%s", body2)
	}
}

// TestHandleNamespace_SurfacesOwnedOrgNamespaceRepos pins issue #115: a user's
// own home lists the repos in the org namespaces they own, so imported org
// repos are discoverable without knowing their URL. A namespace the viewer does
// NOT own must not become its own group, even when it holds a readable repo.
func TestHandleNamespace_SurfacesOwnedOrgNamespaceRepos(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add alice: %v", err)
	}
	bobID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        bobID,
		Handle:      "bob",
		DisplayName: "Bob",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add bob: %v", err)
	}

	// alice owns the "acme" org namespace; bob owns "external".
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle:        "acme",
		GitHubOwner:   "acme",
		DisplayName:   "acme",
		CreatedByULID: uid,
		CreatedAt:     "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add acme: %v", err)
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle:        "external",
		GitHubOwner:   "external",
		DisplayName:   "external",
		CreatedByULID: bobID,
		CreatedAt:     "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add external: %v", err)
	}
	// alice also owns "ghost", but it holds only a repo she can't read.
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle:        "ghost",
		GitHubOwner:   "ghost",
		DisplayName:   "ghost",
		CreatedByULID: uid,
		CreatedAt:     "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add ghost: %v", err)
	}

	testutil.MustRegisterRepo(t, opts, "alice", "site", uid)  // own namespace
	testutil.MustRegisterRepo(t, opts, "acme", "widget", uid) // owned org namespace
	// Private repo in acme (a namespace alice OWNS) but owned by bob: alice
	// cannot read it, so the per-repo CanRead filter must hide it even inside
	// her own owned namespace group.
	testutil.MustRegisterRepo(t, opts, "acme", "secret", bobID)
	// ghost is owned by alice but holds only that unreadable repo, so the whole
	// group is skipped (nothing to discover).
	testutil.MustRegisterRepo(t, opts, "ghost", "hidden", bobID)
	// Public repo in a namespace alice does NOT own: readable, but must not
	// become its own group on alice's home.
	testutil.MustRegisterRepo(t, opts, "external", "tool", bobID)
	if err := opts.Repos.SetVisibility(context.Background(), "external", "tool", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility external/tool: %v", err)
	}

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice?view=repos", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)

	for _, want := range []string{
		`data-dashboard-repo="alice/site"`,  // own namespace repo
		`data-dashboard-scope="acme"`,       // owned org namespace tab
		`data-org-membership="acme"`,        // and its Organizations row
		`href="/acme"`,                      // which links to the namespace
		`data-dashboard-repo="acme/widget"`, // org repo discoverable from home
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
	for _, unwanted := range []string{
		`data-dashboard-scope="external"`, // namespace alice does not own
		`data-dashboard-repo="external/tool"`,
		`data-dashboard-repo="acme/secret"`, // unreadable repo inside an owned namespace
		`data-dashboard-repo="ghost/hidden"`,
	} {
		if strings.Contains(html, unwanted) {
			t.Errorf("response leaked unreadable or non-owned repo %q\nbody:\n%s", unwanted, html)
		}
	}
}

// TestHandleNamespace_OwnedNamespaceGroupsOnlyOnOwnHome pins that owned-
// namespace groups render only on the viewer's own home: viewing another user's
// namespace shows neither that user's owned groups nor the viewer's own.
func TestHandleNamespace_OwnedNamespaceGroupsOnlyOnOwnHome(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	aliceID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        aliceID,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add alice: %v", err)
	}
	bobID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        bobID,
		Handle:      "bob",
		DisplayName: "Bob",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add bob: %v", err)
	}

	// alice owns "acme"; bob owns "beta". Both hold a public repo.
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", DisplayName: "acme",
		CreatedByULID: aliceID, CreatedAt: "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add acme: %v", err)
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "beta", GitHubOwner: "beta", DisplayName: "beta",
		CreatedByULID: bobID, CreatedAt: "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add beta: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "acme", "widget", aliceID)
	if err := opts.Repos.SetVisibility(context.Background(), "acme", "widget", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility acme/widget: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "beta", "tool", bobID)
	if err := opts.Repos.SetVisibility(context.Background(), "beta", "tool", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility beta/tool: %v", err)
	}

	// Bob views alice's home. Neither his own group nor alice's should render.
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  bobID,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice?view=repos", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, unwanted := range []string{
		`id="dashboard-repos"`,        // a foreign home is not a dashboard
		`data-dashboard-scope="acme"`, // alice's org not shown to bob
		`data-dashboard-scope="beta"`, // bob's own org not shown on a foreign home
	} {
		if strings.Contains(html, unwanted) {
			t.Errorf("owned-namespace group leaked on foreign home: %q\nbody:\n%s", unwanted, html)
		}
	}
}

// TestHandleNamespace_SurfacesMemberOrgNamespaceRepos pins the non-creator
// half of issue #115: EnsureOrg stamps CreatedByULID with the FIRST importer
// only, so a later org member who imports into the existing namespace is not
// its creator. Their home must still surface the namespace via their stored
// org membership (the same signal authz uses). A user with no membership
// gets no group, even when the namespace holds a repo they can read (public).
func TestHandleNamespace_SurfacesMemberOrgNamespaceRepos(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	aliceID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        aliceID,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add alice: %v", err)
	}
	// bob is an acme member (stored org_members row) but did not create the
	// namespace; carol has no membership.
	bobID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        bobID,
		Handle:      "bob",
		DisplayName: "Bob",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add bob: %v", err)
	}
	carolID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        carolID,
		Handle:      "carol",
		DisplayName: "Carol",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add carol: %v", err)
	}

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle:         "acme",
		GitHubOwner:    "acme",
		DisplayName:    "acme",
		InstallationID: 7,
		CreatedByULID:  aliceID,
		CreatedAt:      "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add acme: %v", err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
		OrgHandle: "acme", UserULID: bobID,
		Role: registry.OrgRoleMember, CreatedAt: "2026-06-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgMembers.Upsert bob: %v", err)
	}

	// Private org-linked repo: bob reads it via his stored membership.
	if err := opts.Repos.Create(context.Background(), registry.Repo{
		ID:         repotest.ID("acme", "widget"),
		Namespace:  "acme",
		Name:       "widget",
		OwnerULID:  aliceID,
		CreatedAt:  "2026-06-17T00:00:00Z",
		Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "widget", InstallationID: 7},
	}); err != nil {
		t.Fatalf("Repos.Create acme/widget: %v", err)
	}
	// Public repo: readable by everyone, including carol — readability alone
	// must not turn acme into a group on a non-member's home.
	testutil.MustRegisterRepo(t, opts, "acme", "site", aliceID)
	if err := opts.Repos.SetVisibility(context.Background(), "acme", "site", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility acme/site: %v", err)
	}

	fetchHome := func(userULID, handle string) string {
		t.Helper()
		sid := randID(t)
		opts.Sessions.Put(context.Background(), sid, sessions.Session{
			UserULID:  userULID,
			CSRFToken: "csrf-fixture-token",
			ExpiresAt: time.Now().Add(time.Hour),
		})
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/"+handle+"?view=repos", nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /%s: %v", handle, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /%s status: %d", handle, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	bobHTML := fetchHome(bobID, "bob")
	for _, want := range []string{
		`data-dashboard-scope="acme"`,
		`data-dashboard-repo="acme/widget"`, // membership-shared private repo
		`data-dashboard-repo="acme/site"`,
	} {
		if !strings.Contains(bobHTML, want) {
			t.Errorf("member home missing %q\nbody:\n%s", want, bobHTML)
		}
	}

	carolHTML := fetchHome(carolID, "carol")
	if strings.Contains(carolHTML, `data-dashboard-scope="acme"`) {
		t.Errorf("non-member home grew an acme tab\nbody:\n%s", carolHTML)
	}
	if strings.Contains(carolHTML, `data-dashboard-repo="acme/widget"`) {
		t.Errorf("private org repo leaked to non-member home\nbody:\n%s", carolHTML)
	}
}

func testContainsInt64(xs []int64, target int64) bool {
	for _, x := range xs {
		if x == target {
			return true
		}
	}
	return false
}

func seedBareGitRepo(t *testing.T, bare string) string {
	t.Helper()
	work := t.TempDir()
	mustGit(t, "git", "init", "--initial-branch=trunk", work)
	mustGit(t, "git", "-C", work, "config", "user.name", "GitStack Test")
	mustGit(t, "git", "-C", work, "config", "user.email", "gitstack@example.test")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	mustGit(t, "git", "-C", work, "add", "README.md")
	mustGit(t, "git", "-C", work, "commit", "-m", "seed")
	mustGit(t, "git", "-C", work, "remote", "add", "origin", bare)
	mustGit(t, "git", "-C", work, "push", "origin", "trunk")
	return strings.TrimSpace(mustGitOutput(t, "git", "-C", work, "rev-parse", "HEAD"))
}

func mustGit(t *testing.T, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

func mustGitOutput(t *testing.T, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

// TestHandleNamespace_OrgSettingsLinkVisibility pins the discoverability of
// the org settings page: the org home shows a Settings link only to viewers
// who can actually open it (org owners, org admins, and site admins). Plain
// members, non-members, and anonymous visitors see no link.
func TestHandleNamespace_OrgSettingsLinkVisibility(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	addUser := func(handle string, isAdmin bool) (uid, sid string) {
		t.Helper()
		uid, _ = ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{
			ULID: uid, Handle: handle, IsAdmin: isAdmin, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		sid = randID(t)
		opts.Sessions.Put(context.Background(), sid, sessions.Session{
			UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour),
		})
		return uid, sid
	}

	ownerID, ownerSID := addUser("olivia", false)
	adminID, adminSID := addUser("adam", false)
	memberID, memberSID := addUser("mia", false)
	_, outsiderSID := addUser("outsider", false)
	_, rootSID := addUser("root", true) // site admin, not an org member

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", DisplayName: "Acme Inc",
		CreatedByULID: ownerID, CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", ownerID, "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	for uid, role := range map[string]string{adminID: registry.OrgRoleAdmin, memberID: registry.OrgRoleMember} {
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: "acme", UserULID: uid, Role: role, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgMembers.Upsert: %v", err)
		}
	}

	fetch := func(sid string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/acme", nil)
		if sid != "" {
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /acme: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /acme = %d", resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	const link = `href="/acme/-/settings"`
	for name, sid := range map[string]string{"owner": ownerSID, "org admin": adminSID, "site admin": rootSID} {
		if html := fetch(sid); !strings.Contains(html, link) {
			t.Errorf("%s view missing org settings link %s", name, link)
		}
	}
	for name, sid := range map[string]string{"member": memberSID, "non-member": outsiderSID, "anonymous": ""} {
		if html := fetch(sid); strings.Contains(html, link) {
			t.Errorf("%s view leaks org settings link %s", name, link)
		}
	}

	// A user namespace home never shows the link, even to its owner.
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/olivia", nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: ownerSID})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /olivia: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "/-/settings") {
		t.Errorf("user namespace home shows an org settings link\nbody:\n%s", body)
	}
}
