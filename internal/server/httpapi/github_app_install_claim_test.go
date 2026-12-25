package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// noFollow is an HTTP client that hands back redirects instead of following
// them, so a test can inspect each hop of the install/authorize bounce.
var noFollow = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// startGitHubFlow GETs a start route as alice and returns the state GitHub
// would echo back.
func startGitHubFlow(t *testing.T, ts string, path string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts+path, nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("GET %s status = %d; want 302", path, res.StatusCode)
	}
	return stateFromLocation(t, res)
}

func stateFromLocation(t *testing.T, res *http.Response) string {
	t.Helper()
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatalf("Location %q carries no state", res.Header.Get("Location"))
	}
	return state
}

func aliceGET(t *testing.T, rawURL string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

// The exploit: alice starts her own install flow (a valid state), then hits
// the callback with an installation id she has nothing to do with: acme's.
// The callback must record only what GitHub lists for alice's own token, and
// she must not become an acme member.
func TestGitHubAppInstallCallbackIgnoresUnlistedInstallationID(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceWithGitHubToken(t)}, nil)
	provider := &redirectInstallProvider{installs: []githubapp.UserInstallation{{ID: 7, Account: "alice"}}}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	ons := registry.NewOrgNamespacePostgresStore(srv.sqlDB)
	oms := registry.NewOrgMemberPostgresStore(srv.sqlDB)
	if err := ons.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", InstallationID: 42, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	srv.WithOrgNamespaces(ons)
	srv.WithOrgMembers(oms)

	state := startGitHubFlow(t, ts.URL, "/github/install/start?next=%2Falice")
	res := aliceGET(t, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42")
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d; want 302", res.StatusCode)
	}
	assertInstallations(t, srv, "alice", 7)
	alice, _ := srv.users.ByHandle(context.Background(), "alice")
	if _, ok := oms.Get(context.Background(), "acme", alice.ULID); ok {
		t.Fatal("a forged installation_id made alice an acme member")
	}
}

// With no stored user token the callback cannot ask GitHub anything on the
// user's behalf, so it must store nothing and send them through
// authorization; the authorization callback then discovers the installations
// and, for a popup flow, reports the install so the waiting tab retries.
func TestGitHubAppInstallCallbackWithoutTokenAuthorizesFirst(t *testing.T) {
	t.Parallel()
	// alice's GitHub account is connected, so the authorization adds no
	// sign-in method and her device token may run it.
	alice := aliceUser()
	alice.GitHubID = 4100
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	provider := &redirectInstallProvider{installs: []githubapp.UserInstallation{{ID: 42, Account: "alice"}}}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	state := startGitHubFlow(t, ts.URL, "/github/install/start?notify_opener=1&next=%2Falice")
	res := aliceGET(t, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42")
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d; want 302 to authorization", res.StatusCode)
	}
	if loc := res.Header.Get("Location"); !strings.HasPrefix(loc, "https://github.example/user-auth?") {
		t.Fatalf("callback Location = %q; want the user authorization URL", loc)
	}
	assertInstallations(t, srv, "alice")

	authState := stateFromLocation(t, res)
	if authState == state {
		t.Fatal("authorization reused the spent install state")
	}
	res = aliceGET(t, ts.URL+"/github/app/user/callback?state="+url.QueryEscape(authState)+"&code=abc")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("user callback status = %d; want 200 completion page", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "gitstack:github-app-installed") {
		t.Fatalf("completion page does not report the install:\n%s", body)
	}
	assertInstallations(t, srv, "alice", 42)
}

// An install by an account with no GitHub yet, from a browser whose
// sign-in is not recent: the authorization it needs would add GitHub
// sign-in, so the browser re-authenticates first and comes back to start
// that authorization.
func TestGitHubAppInstallCallbackWithoutTokenNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	provider := &redirectInstallProvider{installs: []githubapp.UserInstallation{{ID: 42, Account: "alice"}}}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	sid := aliceBrowser(t, srv, time.Now().Add(-time.Hour))

	res := browserGET(t, ts.URL+"/github/install/start?notify_opener=1&next=%2Falice", sid)
	state := stateFromLocation(t, res)
	res = browserGET(t, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42", sid)
	const want = "/login/reauth?next=%2Fgithub%2Fapp%2Fuser%2Fstart%3Ffor_install%3D1%26next%3D%252Falice%26notify_opener%3D1"
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != want {
		t.Fatalf("callback = %d %q; want 302 to %s", res.StatusCode, res.Header.Get("Location"), want)
	}
	assertInstallations(t, srv, "alice")
}

// A failed discovery stores nothing: the query id is never a fallback.
func TestGitHubAppInstallCallbackDiscoveryFailureStoresNothing(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceWithGitHubToken(t)}, nil)
	provider := &redirectInstallProvider{listErr: errors.New("github is down")}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	state := startGitHubFlow(t, ts.URL, "/github/install/start?next=%2Falice")
	res := aliceGET(t, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42")
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("callback status = %d; want 502", res.StatusCode)
	}
	assertInstallations(t, srv, "alice")
}

// GitHub lists an org's installation to anyone with access to one of its
// repos, outside collaborators included. The install callback records the
// installation either way but makes the user an org member only when GitHub
// confirms the membership.
func TestGitHubAppInstallCallbackAddsOnlyConfirmedOrgMembers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		member bool
	}{{"outside collaborator", false}, {"org member", true}} {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceWithGitHubToken(t)}, nil)
			provider := &redirectInstallProvider{
				installs: []githubapp.UserInstallation{{ID: 42, Account: "acme", AccountType: githubapp.AccountTypeOrganization}},
				members:  map[string]bool{"acme": tc.member},
			}
			srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
			ons := registry.NewOrgNamespacePostgresStore(srv.sqlDB)
			oms := registry.NewOrgMemberPostgresStore(srv.sqlDB)
			if err := ons.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", InstallationID: 42, CreatedAt: "t"}); err != nil {
				t.Fatal(err)
			}
			srv.WithOrgNamespaces(ons)
			srv.WithOrgMembers(oms)

			state := startGitHubFlow(t, ts.URL, "/github/install/start?next=%2Falice")
			res := aliceGET(t, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42")
			if res.StatusCode != http.StatusFound {
				t.Fatalf("callback status = %d; want 302", res.StatusCode)
			}
			assertInstallations(t, srv, "alice", 42)
			alice, _ := srv.users.ByHandle(context.Background(), "alice")
			if _, ok := oms.Get(context.Background(), "acme", alice.ULID); ok != tc.member {
				t.Fatalf("acme membership = %v; want %v", ok, tc.member)
			}
		})
	}
}
