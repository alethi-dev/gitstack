package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The pages that need a GitHub account (repository create and import, org
// create) send a viewer with none (a passkey or OIDC signup) to Connect
// GitHub, on a server that has the GitHub App, and only once: a viewer
// with a GitHub login, an authorization or an installation sees the page
// as before, which is production's case.

// connectFirstServer is a server with the GitHub App and one signed-in
// viewer u. creates records the create requests that reached the API.
func connectFirstServer(t *testing.T, u users.User, app bool) (base, sid string, creates *[]uiserver.GitHubCreateRequest) {
	t.Helper()
	return connectFirstServerWith(t, u, app, nil)
}

// connectFirstServerWith is connectFirstServer with extra applied to the
// options after its own GitHub App wiring.
func connectFirstServerWith(t *testing.T, u users.User, app bool, extra func(*uiserver.Options)) (base, sid string, creates *[]uiserver.GitHubCreateRequest) {
	t.Helper()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var reqs []uiserver.GitHubCreateRequest
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.GitHubOAuthEnabled = true
		if !app {
			return
		}
		o.GitHubAppEnabled = true
		o.GitHubAppMode = "github"
		o.GitHubAppProvider = provider
		o.CreateGitHubRepo = func(_ context.Context, req uiserver.GitHubCreateRequest) (registry.Repo, bool, error) {
			reqs = append(reqs, req)
			return registry.Repo{Namespace: req.Namespace, Name: req.Name}, true, nil
		}
		o.GitHubImportListing = func(context.Context, uiserver.GitHubImportListingRequest) (uiserver.GitHubImportListing, error) {
			return uiserver.GitHubImportListing{Reconnect: true}, nil
		}
		if extra != nil {
			extra(o)
		}
	})
	u.ULID, _ = ulid.New()
	u.CreatedAt = "2026-05-22T00:00:00Z"
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	sid = randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: u.ULID, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return hs.URL, sid, &reqs
}

func connectFirstCreate(t *testing.T, base, sid string, form url.Values) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/pk/create/github", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("create: %d\n%s", res.StatusCode, body)
	}
	return string(body)
}

func connectFirstGet(t *testing.T, base, sid, path string) string {
	t.Helper()
	_, body := getImportPage(t, base, sid, path)
	return body
}

func TestGitHubCreate_ConnectFirst(t *testing.T) {
	t.Parallel()
	form := url.Values{"name": {"widget"}, "visibility": {"private"}}

	// No GitHub account: the card's GitHub account field is optional, an
	// empty one connects first, and nothing reaches GitHub.
	base, sid, creates := connectFirstServer(t, users.User{Handle: "pk"}, true)
	if owner := ownerField(t, connectFirstGet(t, base, sid, "/pk")); strings.Contains(owner, "required") {
		t.Errorf("unconnected viewer's owner field is required: %s", owner)
	}
	body := connectFirstCreate(t, base, sid, form)
	for _, want := range []string{
		"Connect GitHub so GitStack can create the repository under your GitHub account.",
		`data-waiting-auth="true"`, `data-open-auth="true"`,
		`data-auth-url="/github/app/user/start?notify_opener=1&amp;next=%2Fpk"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("unconnected create missing %q\n%s", want, body)
		}
	}
	if len(*creates) != 0 {
		t.Errorf("create reached the API: %+v", *creates)
	}
	// The resubmit after the connect popup asks for the owner instead of
	// connecting again: no loop when the connect left no login.
	waited := url.Values{"name": {"widget"}, "visibility": {"private"}, "github_user_auth_wait": {"1"}}
	if body := connectFirstCreate(t, base, sid, waited); !strings.Contains(body, "Enter a GitHub account or organization.") ||
		strings.Contains(body, "Connect GitHub so") {
		t.Errorf("resubmit after connect:\n%s", body)
	}

	// After the connect, the account is recorded with its login (the
	// callback's SetGitHubAccount; TestGitHubConnectThenCreateDefaultsTheOwner
	// in httpapi), so the card's resubmit creates under it.
	base, sid, creates = connectFirstServer(t, users.User{Handle: "pk", GitHubID: 41, GitHubLogin: "pk-gh", GitHubAppAccessToken: "enc:token"}, true)
	if body := connectFirstCreate(t, base, sid, waited); len(*creates) != 1 || (*creates)[0].GitHubOwner != "pk-gh" {
		t.Errorf("resubmit after a recorded connect: creates %+v\n%s", *creates, body)
	}

	// Production's case: a GitHub login is the owner, as before.
	base, sid, creates = connectFirstServer(t, users.User{Handle: "pk", GitHubID: 41, GitHubLogin: "pk-gh"}, true)
	if owner := ownerField(t, connectFirstGet(t, base, sid, "/pk")); !strings.Contains(owner, "required") || !strings.Contains(owner, `value="pk-gh"`) {
		t.Errorf("GitHub viewer's owner field: %s", owner)
	}
	body = connectFirstCreate(t, base, sid, form)
	if strings.Contains(body, "Connect GitHub so") || len(*creates) != 1 || (*creates)[0].GitHubOwner != "pk-gh" {
		t.Errorf("GitHub viewer: creates %+v\n%s", *creates, body)
	}

	// A viewer who connected without a login (an authorization stored)
	// is not sent round again.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk", GitHubAppAccessToken: "enc:token"}, true)
	if body := connectFirstCreate(t, base, sid, form); !strings.Contains(body, "Enter a GitHub account or organization.") {
		t.Errorf("connected viewer without a login:\n%s", body)
	}

	// No GitHub App: said plainly, before any owner question.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk"}, false)
	if body := connectFirstCreate(t, base, sid, form); !strings.Contains(body, "GitHub repo creation is not configured on this server.") ||
		strings.Contains(body, "/github/app/user/start?notify_opener") {
		t.Errorf("no GitHub App:\n%s", body)
	}
}

func TestOrgCreateForm_ConnectFirst(t *testing.T) {
	t.Parallel()
	base, sid, _ := connectFirstServer(t, users.User{Handle: "pk"}, true)
	body := connectFirstGet(t, base, sid, "/-/orgs/new")
	if !strings.Contains(body, "data-org-create-connect") || !strings.Contains(body, `href="/github/app/user/start?next=%2Fpk"`) ||
		strings.Contains(body, "Install on an organization") {
		t.Errorf("unconnected org create:\n%s", body)
	}
	// An App installation alone is not a connected GitHub account.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk", GitHubInstallations: []int64{1}}, true)
	if body := connectFirstGet(t, base, sid, "/-/orgs/new"); !strings.Contains(body, "data-org-create-connect") {
		t.Errorf("installation-only org create:\n%s", body)
	}
	// Production's case: a GitHub viewer with no installation gets the
	// install guidance, as before.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk", GitHubID: 41, GitHubLogin: "pk-gh"}, true)
	body = connectFirstGet(t, base, sid, "/-/orgs/new")
	if strings.Contains(body, "data-org-create-connect") || !strings.Contains(body, "Install on an organization") {
		t.Errorf("GitHub viewer org create:\n%s", body)
	}
	// No GitHub App: said plainly.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk"}, false)
	if body := connectFirstGet(t, base, sid, "/-/orgs/new"); !strings.Contains(body, "Organization creation is not configured on this server.") {
		t.Errorf("no GitHub App:\n%s", body)
	}
}

func TestImportConnectPage_ConnectFirst(t *testing.T) {
	t.Parallel()
	base, sid, _ := connectFirstServer(t, users.User{Handle: "pk"}, true)
	body := connectFirstGet(t, base, sid, "/-/import/github")
	if !strings.Contains(body, `data-testid="import-connect"`) || strings.Contains(body, "Reconnect GitHub") ||
		!strings.Contains(body, `/github/app/user/start?next=%2F-%2Fimport%2Fgithub`) {
		t.Errorf("unconnected import:\n%s", body)
	}
	if strings.Contains(body, "Reconnect needed") || !strings.Contains(body, "Not connected") {
		t.Errorf("unconnected import's rail asks to reconnect:\n%s", body)
	}
	assertNoEmDash(t, body)
	// Production's case: a GitHub viewer whose authorization lapsed is
	// asked to reconnect, as before.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk", GitHubID: 41, GitHubLogin: "pk-gh"}, true)
	body = connectFirstGet(t, base, sid, "/-/import/github")
	if strings.Contains(body, `data-testid="import-connect"`) || !strings.Contains(body, `data-testid="import-reconnect"`) ||
		!strings.Contains(body, "Reconnect needed") {
		t.Errorf("GitHub viewer import:\n%s", body)
	}
	// No GitHub App: said plainly.
	base, sid, _ = connectFirstServer(t, users.User{Handle: "pk"}, false)
	if body := connectFirstGet(t, base, sid, "/-/import/github"); !strings.Contains(body, "GitHub import is not configured on this server.") ||
		strings.Contains(body, "gs repo import github") {
		t.Errorf("no GitHub App:\n%s", body)
	}
}

// The local GitHub App stand-in lists its accounts for anyone. A viewer
// with no GitHub is still asked to connect, and the listing, which would
// record those installations as theirs, is never read.
func TestImportConnectPage_ConnectFirstWithoutListing(t *testing.T) {
	t.Parallel()
	listed := 0
	base, sid, _ := connectFirstServerWith(t, users.User{Handle: "pk"}, true, func(o *uiserver.Options) {
		o.GitHubImportListing = func(context.Context, uiserver.GitHubImportListingRequest) (uiserver.GitHubImportListing, error) {
			listed++
			return uiserver.GitHubImportListing{Accounts: []uiserver.GitHubImportAccount{{Login: "local", State: uiserver.ImportAccountReady}}}, nil
		}
	})
	body := connectFirstGet(t, base, sid, "/-/import/github")
	if !strings.Contains(body, `data-testid="import-connect"`) || strings.Contains(body, `data-import-account="local"`) ||
		strings.Contains(body, "Reconnect") || !strings.Contains(body, "Not connected") {
		t.Errorf("unconnected import with the stand-in's accounts:\n%s", body)
	}
	if listed != 0 {
		t.Errorf("the listing was read %d times for a viewer with no GitHub", listed)
	}
	// Choose and Review go back to Connect.
	for _, p := range []string{"/-/import/github/choose", "/-/import/github/review?repo=local%2Fr"} {
		if code, body := getImportPage(t, base, sid, p); code != http.StatusSeeOther || !strings.Contains(body, `href="/-/import/github"`) {
			t.Errorf("%s did not send an unconnected viewer to Connect: %d\n%s", p, code, body)
		}
	}
	if listed != 0 {
		t.Errorf("the listing was read %d times for a viewer with no GitHub", listed)
	}

	// Connected later: the same listing shows.
	base, sid, _ = connectFirstServerWith(t, users.User{Handle: "pk", GitHubID: 41, GitHubLogin: "pk-gh"}, true, func(o *uiserver.Options) {
		o.GitHubImportListing = func(context.Context, uiserver.GitHubImportListingRequest) (uiserver.GitHubImportListing, error) {
			return uiserver.GitHubImportListing{Accounts: []uiserver.GitHubImportAccount{{Login: "pk-gh", State: uiserver.ImportAccountReady}}}, nil
		}
	})
	if body := connectFirstGet(t, base, sid, "/-/import/github"); strings.Contains(body, `data-testid="import-connect"`) ||
		!strings.Contains(body, `data-import-account="pk-gh"`) {
		t.Errorf("connected viewer import:\n%s", body)
	}
}

// ownerField is the create card's GitHub account input.
func ownerField(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="github-create-owner"`)
	if i < 0 {
		t.Fatalf("no owner field:\n%s", body)
	}
	return body[i : i+strings.Index(body[i:], ">")]
}

// The import card's connect step resubmits with github_auth_wait=1 when
// the GitHub tab comes back. Still unconnected (they closed the tab), it
// keeps waiting with the Connect link and opens no second tab; connected,
// it imports.
func TestNamespaceImport_ConnectResubmit(t *testing.T) {
	t.Parallel()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var imports []uiserver.GitHubImportRequest
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.GitHubAppEnabled = true
		o.GitHubAppMode = "github"
		o.GitHubAppProvider = provider
		o.ImportGitHubRepo = func(_ context.Context, req uiserver.GitHubImportRequest) (registry.Repo, error) {
			imports = append(imports, req)
			if req.Caller.GitHubUnconnected() {
				return registry.Repo{}, &uiserver.GitHubRepoError{Status: http.StatusForbidden, Code: "github_app_user_auth_required",
					Message: "Connect GitHub so GitStack can check the repository is yours or your organization's, then retry."}
			}
			return registry.Repo{Namespace: req.Caller.Handle, Name: req.Repo}, nil
		}
	})
	u := users.User{Handle: "pk", CreatedAt: "2026-05-22T00:00:00Z"}
	u.ULID, _ = ulid.New()
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: u.ULID, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	post := func(form url.Values) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, hs.URL+"/pk/import/github", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Location"), string(body)
	}

	// First submit: Connect, in a new tab, before any import.
	_, _, body := post(url.Values{"github_repo": {"pk-gh/tools"}})
	for _, want := range []string{"connect your GitHub account", `data-open-install="true"`, `data-waiting-install="true"`, ">Connect GitHub</a>"} {
		if !strings.Contains(body, want) {
			t.Errorf("first submit missing %q:\n%s", want, body)
		}
	}
	if len(imports) != 0 {
		t.Errorf("the first submit reached the import %d times", len(imports))
	}

	// The tab came back, still unconnected: waiting, no second tab.
	resubmit := url.Values{"github_repo": {"pk-gh/tools"}, "github_auth_wait": {"1"}}
	_, _, body = post(resubmit)
	for _, want := range []string{"connect your GitHub account", `data-open-install="false"`, `data-waiting-install="true"`, ">Connect GitHub</a>"} {
		if !strings.Contains(body, want) {
			t.Errorf("unconnected resubmit missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "organization membership") || strings.Contains(body, "Reconnect") {
		t.Errorf("unconnected resubmit asks to reconnect:\n%s", body)
	}

	// Connected: the resubmit imports.
	if _, err := opts.Users.SetGitHubAccount(context.Background(), u.ULID, users.GitHubAccount{ID: 4242, Login: "pk-gh"}); err != nil {
		t.Fatal(err)
	}
	code, loc, body := post(resubmit)
	if strings.Contains(body, "connect your GitHub account") || (code != http.StatusOK && code != http.StatusSeeOther) {
		t.Fatalf("connected resubmit = %d %s\n%s", code, loc, body)
	}
	if n := len(imports); n != 2 || imports[n-1].Caller.GitHubLogin != "pk-gh" || imports[n-1].Owner != "pk-gh" {
		t.Errorf("imports = %+v; want the connected resubmit to import pk-gh/tools", imports)
	}
}
