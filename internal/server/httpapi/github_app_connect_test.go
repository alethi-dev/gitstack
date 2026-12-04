package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// connectGitHub runs alice's Connect GitHub round trip against provider,
// from a browser she signed in to just now, and returns the callback's
// response.
func connectGitHub(t *testing.T, srv *Server, ts string, provider *redirectInstallProvider) *http.Response {
	t.Helper()
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	sid := aliceBrowser(t, srv, time.Now())
	state := stateFromLocation(t, wantGitHubAuthorize(t, browserGET(t, ts+"/github/app/user/start?next=%2Falice", sid)))
	return browserGET(t, ts+"/github/app/user/callback?state="+url.QueryEscape(state)+"&code=abc", sid)
}

// aliceBrowser gives alice a browser session whose sign-in was at
// authedAt, and returns its cookie value.
func aliceBrowser(t *testing.T, srv *Server, authedAt time.Time) string {
	t.Helper()
	alice, ok := srv.users.ByHandle(context.Background(), "alice")
	if !ok {
		t.Fatal("alice missing")
	}
	const sid = "alice-browser"
	// A full TTL left, so the auth middleware does not renew it.
	srv.sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: alice.ULID, CSRFToken: "alice-csrf", ExpiresAt: time.Now().Add(sessions.TTL), AuthedAt: authedAt,
	})
	return sid
}

// browserGET GETs rawURL from the browser holding session sid, handing
// back a redirect instead of following it.
func browserGET(t *testing.T, rawURL, sid string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := noFollow.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

// wantGitHubAuthorize fails unless res sends the browser to GitHub's
// authorize page, and returns it.
func wantGitHubAuthorize(t *testing.T, res *http.Response) *http.Response {
	t.Helper()
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "https://github.example/user-auth?") {
		t.Fatalf("status %d, Location %q; want 302 to the user authorization URL", res.StatusCode, loc)
	}
	return res
}

// auditActions is the audit log's actions, oldest first.
func auditActions(t *testing.T, srv *Server) []string {
	t.Helper()
	rows, err := adminstate.ListAudit(context.Background(), db.New(srv.sqlDB), adminstate.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i].Action)
	}
	return out
}

// storedGitHub is handle's stored GitHub account and whether a user token
// is stored.
func storedGitHub(t *testing.T, srv *Server, handle string) (users.GitHubAccount, bool) {
	t.Helper()
	u, ok := srv.users.ByHandle(context.Background(), handle)
	if !ok {
		t.Fatalf("user %s missing", handle)
	}
	return users.GitHubAccount{ID: u.GitHubID, Login: u.GitHubLogin, AvatarURL: u.GitHubAvatarURL}, u.GitHubAppAccessToken != ""
}

// Connect GitHub records the account GitHub says the token belongs to.
func TestGitHubConnectRecordsTheAccount(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = "" // no GitHub account yet
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)

	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{
		account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH", AvatarURL: "https://avatars.example/u/4100"},
	})
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/alice" {
		t.Fatalf("callback = %d %q; want 302 to /alice", res.StatusCode, res.Header.Get("Location"))
	}
	acct, token := storedGitHub(t, srv, "alice")
	if want := (users.GitHubAccount{ID: 4100, Login: "Alice-GH", AvatarURL: "https://avatars.example/u/4100"}); acct != want || !token {
		t.Fatalf("stored = %+v, token %v; want %+v with a token", acct, token, want)
	}
}

// A first connect also makes the account alice's GitHub sign-in, and that
// is audited as the Settings link is.
func TestGitHubConnectFirstAuditsTheSignIn(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)

	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH"}})
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback = %d; want 302", res.StatusCode)
	}
	id := users.GitHubIdentity(4100, "")
	if u, ok, err := srv.users.ByIdentity(context.Background(), id.Method, id.Provider, id.Subject); err != nil || !ok || u.Handle != "alice" {
		t.Fatalf("GitHub 4100 signs in %+v (ok %v, err %v); want alice", u, ok, err)
	}
	rows, err := adminstate.ListAudit(context.Background(), db.New(srv.sqlDB), adminstate.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "auth.method_add" || rows[0].TargetID != alice.ULID {
		t.Fatalf("audit = %+v; want one auth.method_add for alice", rows)
	}
	for k, want := range map[string]string{"method": users.MethodGitHub, "subject": "4100", "login": "Alice-GH"} {
		if !strings.Contains(rows[0].Args, `"`+k+`":"`+want+`"`) {
			t.Errorf("audit args %s; want %s %q", rows[0].Args, k, want)
		}
	}
}

// A first connect stores the account's emails with the token in hand:
// the public email as the account email, and every verified one.
func TestGitHubConnectFirstStoresTheEmails(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{
		account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH", Email: "alice@example.com"},
		emails: []githubapp.UserEmail{
			{Email: "alice@private.example", Primary: true, Verified: true},
			{Email: "alice@example.com", Verified: true},
			{Email: "old@example.com"},
		},
	})
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback = %d; want 302", res.StatusCode)
	}
	wantGitHubEmails(t, srv, alice.ULID, "alice@example.com", "alice@example.com", "alice@private.example")
}

// With no public email the primary verified one is the account email; a
// list GitHub will not give (no Email addresses permission) stores the
// public email alone and the connect still succeeds.
func TestGitHubConnectFirstEmailsFallbacks(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	connectGitHub(t, srv, ts.URL, &redirectInstallProvider{
		account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH"},
		emails:  []githubapp.UserEmail{{Email: "alice@private.example", Primary: true, Verified: true}},
	})
	wantGitHubEmails(t, srv, alice.ULID, "alice@private.example", "alice@private.example")

	alice = aliceUser()
	alice.GitHubLogin = ""
	srv, ts = newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{
		account:   githubapp.UserAccount{ID: 4200, Login: "Alice-GH", Email: "alice@example.com"},
		emailsErr: errors.New("403 Resource not accessible by integration"),
	})
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback = %d; want 302", res.StatusCode)
	}
	wantGitHubEmails(t, srv, alice.ULID, "alice@example.com")
}

// A first connect from a browser whose sign-in is not recent goes to the
// re-authentication page before GitHub, and comes back to the start.
func TestGitHubConnectFirstNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.WithGitHubApp(&redirectInstallProvider{account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH"}}, githubapp.NewPendingStore(timeNow), nil)
	sid := aliceBrowser(t, srv, time.Now().Add(-time.Hour))

	res := browserGET(t, ts.URL+"/github/app/user/start?notify_opener=1&next=%2Falice", sid)
	want := reauthPageURL("/github/app/user/start?notify_opener=1&next=%2Falice", "")
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != want {
		t.Fatalf("start = %d %q; want 302 to %s", res.StatusCode, res.Header.Get("Location"), want)
	}
	// Signed in again, the same start goes on to GitHub.
	aliceBrowser(t, srv, time.Now())
	wantGitHubAuthorize(t, browserGET(t, ts.URL+"/github/app/user/start?notify_opener=1&next=%2Falice", sid))
}

// A sign-in that ages past the window while GitHub is out: the callback
// stores nothing and starts the connect over after a fresh sign-in.
func TestGitHubConnectFirstRechecksAtTheCallback(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.WithGitHubApp(&redirectInstallProvider{account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH"}}, githubapp.NewPendingStore(timeNow), nil)
	sid := aliceBrowser(t, srv, time.Now())
	state := stateFromLocation(t, wantGitHubAuthorize(t, browserGET(t, ts.URL+"/github/app/user/start?for_install=1&notify_opener=1&next=%2Falice", sid)))

	aliceBrowser(t, srv, time.Now().Add(-time.Hour))
	res := browserGET(t, ts.URL+"/github/app/user/callback?state="+url.QueryEscape(state)+"&code=abc", sid)
	want := reauthPageURL("/github/app/user/start?for_install=1&next=%2Falice&notify_opener=1", "")
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != want {
		t.Fatalf("callback = %d %q; want 302 to %s", res.StatusCode, res.Header.Get("Location"), want)
	}
	if acct, token := storedGitHub(t, srv, "alice"); acct.ID != 0 || token {
		t.Fatalf("after the refusal: %+v, token %v; want nothing stored", acct, token)
	}
	if got := auditActions(t, srv); len(got) != 0 {
		t.Errorf("audit = %v; want none", got)
	}
}

// Connecting again, for the account alice has, adds no sign-in method, so
// it needs no recent sign-in and writes no audit row.
func TestGitHubConnectAgainNeedsNoRecentSignIn(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubID = 4100
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.WithGitHubApp(&redirectInstallProvider{account: githubapp.UserAccount{ID: 4100, Login: "alice"}}, githubapp.NewPendingStore(timeNow), nil)
	sid := aliceBrowser(t, srv, time.Now().Add(-time.Hour))

	state := stateFromLocation(t, wantGitHubAuthorize(t, browserGET(t, ts.URL+"/github/app/user/start?next=%2Falice", sid)))
	res := browserGET(t, ts.URL+"/github/app/user/callback?state="+url.QueryEscape(state)+"&code=abc", sid)
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/alice" {
		t.Fatalf("callback = %d %q; want 302 to /alice", res.StatusCode, res.Header.Get("Location"))
	}
	if _, token := storedGitHub(t, srv, "alice"); !token {
		t.Fatal("the token was not stored")
	}
	if got := auditActions(t, srv); len(got) != 0 {
		t.Errorf("audit = %v; want none", got)
	}
}

// A first connect needs a browser's recent sign-in: a device token has
// none, so it is refused with where to sign in again.
func TestGitHubConnectFirstRefusesATokenCaller(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.WithGitHubApp(&redirectInstallProvider{}, githubapp.NewPendingStore(timeNow), nil)

	res := aliceGET(t, ts.URL+"/github/app/user/start?next=%2Falice")
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("start status = %d; want 403", res.StatusCode)
	}
	if b := decodeAPIErr(t, res); b.Error.Code != codeReauthRequired {
		t.Fatalf("code = %q; want %s", b.Error.Code, codeReauthRequired)
	}
}

// The account the user already has: its login and avatar are refreshed.
func TestGitHubConnectSameAccountRefreshes(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubID, alice.GitHubLogin = 4100, "alice-old"
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)

	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{
		account: githubapp.UserAccount{ID: 4100, Login: "alice-new"},
	})
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/alice" {
		t.Fatalf("callback = %d %q; want 302 to /alice", res.StatusCode, res.Header.Get("Location"))
	}
	if acct, token := storedGitHub(t, srv, "alice"); acct.ID != 4100 || acct.Login != "alice-new" || !token {
		t.Fatalf("stored = %+v, token %v; want 4100 alice-new with a token", acct, token)
	}
}

// A token for another GitHub account than the user's own, or for one
// another user holds, is refused: nothing about the account changes, the
// token is not stored, and the settings page says why.
func TestGitHubConnectRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		aliceGHID int64
		account   githubapp.UserAccount
		code      string
	}{
		{name: "mismatch", aliceGHID: 4100, account: githubapp.UserAccount{ID: 4200, Login: "someone-else"}, code: "github_account_mismatch"},
		{name: "taken", aliceGHID: 0, account: githubapp.UserAccount{ID: 4300, Login: "bob-gh"}, code: "github_account_taken"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			alice := aliceUser()
			alice.GitHubID = c.aliceGHID
			if c.aliceGHID == 0 {
				alice.GitHubLogin = ""
			}
			bob := bobUser()
			bob.GitHubID, bob.GitHubLogin = 4300, "bob-gh"
			srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, nil)
			before, _ := storedGitHub(t, srv, "alice")

			res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{account: c.account})
			if want := "/settings?err=" + c.code + "#account"; res.StatusCode != http.StatusFound || res.Header.Get("Location") != want {
				t.Fatalf("callback = %d %q; want 302 to %s", res.StatusCode, res.Header.Get("Location"), want)
			}
			after, token := storedGitHub(t, srv, "alice")
			if after != before || token {
				t.Fatalf("after refusal: %+v, token %v; want %+v and no token", after, token, before)
			}
			if acct, _ := storedGitHub(t, srv, "bob"); acct.ID != 4300 {
				t.Fatalf("bob's account = %+v; want 4300 kept", acct)
			}
		})
	}
}

// When GitHub cannot say whose token it is, nothing is stored.
func TestGitHubConnectLookupFailureStoresNothing(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)

	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{accountErr: errors.New("github is down")})
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("callback status = %d; want 502", res.StatusCode)
	}
	if b := decodeAPIErr(t, res); b.Error.Code != "github_user_lookup" {
		t.Fatalf("code = %q; want github_user_lookup", b.Error.Code)
	}
	if acct, token := storedGitHub(t, srv, "alice"); acct.ID != 0 || token {
		t.Fatalf("after a failed lookup: %+v, token %v; want nothing stored", acct, token)
	}
}

// Local mode names no account: the token is stored and nothing recorded,
// as before.
func TestGitHubConnectLocalModeRecordsNothing(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)

	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{})
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d; want 302", res.StatusCode)
	}
	if acct, token := storedGitHub(t, srv, "alice"); acct.ID != 0 || !token {
		t.Fatalf("local mode: %+v, token %v; want no account and a token", acct, token)
	}
}

// ownerRecordingProvider records the owner a GitHub repository create
// was asked for.
type ownerRecordingProvider struct {
	redirectInstallProvider
	createdOwner string
}

func (p *ownerRecordingProvider) CreateRepo(_ context.Context, _ string, req githubapp.CreateRepoRequest) (githubapp.RepoInfo, error) {
	p.createdOwner = req.Owner
	return githubapp.RepoInfo{}, githubapp.ErrRepoAlreadyExists
}

// An account with no GitHub login (a passkey or OIDC signup) that connects
// GitHub from the create card, as sign-in stack 12's connect-first sends
// it to: the callback records the account GitHub names (GET /user, then
// SetGitHubAccount), so the create the card resubmits with no owner
// creates under that login.
func TestGitHubConnectThenCreateDefaultsTheOwner(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	p := &ownerRecordingProvider{redirectInstallProvider: redirectInstallProvider{
		account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH"},
	}}
	srv.WithGitHubApp(p, githubapp.NewPendingStore(timeNow), nil)
	// The create card's authorize link: notify_opener, back to /alice.
	sid := aliceBrowser(t, srv, time.Now())
	state := stateFromLocation(t, wantGitHubAuthorize(t, browserGET(t, ts.URL+"/github/app/user/start?notify_opener=1&next=%2Falice", sid)))
	res := browserGET(t, ts.URL+"/github/app/user/callback?state="+url.QueryEscape(state)+"&code=abc", sid)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d; want the completion page", res.StatusCode)
	}
	fresh, ok := srv.users.ByHandle(context.Background(), "alice")
	if !ok || fresh.GitHubLogin != "Alice-GH" {
		t.Fatalf("after connect: %+v; want the login Alice-GH recorded", fresh)
	}
	_, _, err := srv.CreateGitHubRepo(context.Background(), uiserver.GitHubCreateRequest{Caller: fresh, Namespace: "alice", Name: "widget"})
	var refusal *uiserver.GitHubRepoError
	if !errors.As(err, &refusal) || refusal.Code != "github_repo_exists" {
		t.Fatalf("create = %v; want the stub's github_repo_exists", err)
	}
	if p.createdOwner != "Alice-GH" {
		t.Fatalf("created under %q; want the recorded login Alice-GH", p.createdOwner)
	}
}
