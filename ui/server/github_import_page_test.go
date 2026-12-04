package server_test

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// importPageFixture boots the UI with listing as the import listing and a
// signed-in viewer; it returns the base URL and the session id.
func importPageFixture(t *testing.T, listing uiserver.GitHubImportListing, configure func(*uiserver.Options)) (string, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubImportListing = func(context.Context, uiserver.GitHubImportListingRequest) (uiserver.GitHubImportListing, error) {
			return listing, nil
		}
		if configure != nil {
			configure(opts)
		}
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", GitHubLogin: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return hs.URL, sid
}

func getImportPage(t *testing.T, base, sid, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func sampleImportListing() uiserver.GitHubImportListing {
	free := uiserver.GitHubImportPlan{Tier: "free", Enforced: true, MaxRepos: 3, Repos: 1, PoolBytes: 1 << 30, UsedBytes: 210 << 20, RepoCapBytes: 500 << 20, RepoCapIsPlan: true, MaxMembers: 3}
	return uiserver.GitHubImportListing{Accounts: []uiserver.GitHubImportAccount{
		{Login: "alice", AvatarURL: "https://avatars.githubusercontent.com/u/1?v=4", State: uiserver.ImportAccountReady, InstallationID: 1, AllRepos: true, Namespace: "alice", Plan: free,
			ConfigureURL: "https://github.com/settings/installations/1",
			Repos: []uiserver.GitHubImportRepo{
				{Owner: "alice", Name: "dotfiles", Private: true, SizeBytes: 12 << 20},
				{Owner: "alice", Name: "gitstack", SizeBytes: 210 << 20, Blocked: uiserver.ImportRepoImported, ImportedAs: "alice/gitstack"},
				{Owner: "alice", Name: "photos", SizeBytes: 1840 << 20, Blocked: uiserver.ImportRepoTooLarge},
			}},
		{Login: "northwind", Org: true, State: uiserver.ImportAccountReady, InstallationID: 3, Namespace: "northwind", NewOrg: true, Plan: free,
			Repos: []uiserver.GitHubImportRepo{{Owner: "northwind", Name: "web", SizeBytes: 120 << 20}}},
		{Login: "fabrikam", Org: true, State: uiserver.ImportAccountAppNotInstalled, ActionURL: "/github/install/start"},
		{Login: "adatum", Org: true, State: uiserver.ImportAccountSSORequired, ActionURL: "https://github.com/orgs/adatum/sso"},
	}}
}

// offsiteLink matches an <a> whose href leaves the app: a GitHub page or a
// /github/ route that redirects to one.
var offsiteLink = regexp.MustCompile(`<a [^>]*href="(?:/github/|https://github\.com/)[^"]*"[^>]*>`)

// assertOffsiteLinksSkipBoost checks every link that leaves the app opts out
// of hx-boost: a boosted click fetches it with XHR, follows the redirect to
// github.com, and CORS turns it into a network error.
func assertOffsiteLinksSkipBoost(t *testing.T, body string, wantAtLeast int) {
	t.Helper()
	links := offsiteLink.FindAllString(body, -1)
	if len(links) < wantAtLeast {
		t.Fatalf("found %d off-site links; want at least %d", len(links), wantAtLeast)
	}
	for _, l := range links {
		if !strings.Contains(l, `hx-boost="false"`) {
			t.Errorf("off-site link is boosted: %s", l)
		}
	}
}

func assertNoEmDash(t *testing.T, body string) {
	t.Helper()
	if strings.Contains(body, "—") {
		t.Error("page copy has an em dash")
	}
}

func TestImportConnectPage_Accounts(t *testing.T) {
	t.Parallel()
	base, sid := importPageFixture(t, sampleImportListing(), nil)
	code, body := getImportPage(t, base, sid, "/-/import/github")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{
		`data-import-account="alice"`, "App installed on all repositories. Imports go to",
		`data-import-account="northwind"`, "New organization", "Importing creates the",
		`data-import-account="fabrikam"`, "Not installed", "Install or request",
		`data-import-account="adatum"`, "SSO required", "Authorize SSO",
		"2 accounts ready · 4 repositories available", "2 accounts need attention",
		`src="https://avatars.githubusercontent.com/u/1?v=4" alt="" loading="lazy" data-remove-on-error`,
		`href="/-/import/github/choose"`, "/static/import-github.js",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("connect page missing %q", want)
		}
	}
	if strings.Contains(body, "Reconnect GitHub") {
		t.Error("a usable sign-in shows the reconnect banner")
	}
	// Install on another account, Install or request, Configure on GitHub,
	// Authorize SSO.
	assertOffsiteLinksSkipBoost(t, body, 4)
	// Install on another account opens a new tab and reloads the list when
	// the viewer comes back.
	if !strings.Contains(body, `target="_blank" rel="noopener" data-import-refetch-on-return hx-boost="false">Install on another account`) {
		t.Error("Install on another account does not open a new tab that refetches on return")
	}
	assertNoEmDash(t, body)
}

// An unusable sign-in shows one reconnect banner and nothing per account.
func TestImportConnectPage_Reconnect(t *testing.T) {
	t.Parallel()
	base, sid := importPageFixture(t, uiserver.GitHubImportListing{Reconnect: true}, nil)
	_, body := getImportPage(t, base, sid, "/-/import/github")
	if n := strings.Count(body, `data-testid="import-reconnect"`); n != 1 {
		t.Fatalf("reconnect banners = %d; want 1", n)
	}
	if !strings.Contains(body, `/github/app/user/start?next=%2F-%2Fimport%2Fgithub`) {
		t.Error("reconnect does not come back to the import page")
	}
	assertOffsiteLinksSkipBoost(t, body, 1)
	if strings.Contains(body, "data-import-account=") {
		t.Error("reconnect state lists accounts")
	}
}

func TestImportConnectPage_FirstRun(t *testing.T) {
	t.Parallel()
	base, sid := importPageFixture(t, uiserver.GitHubImportListing{}, nil)
	_, body := getImportPage(t, base, sid, "/-/import/github")
	assertOffsiteLinksSkipBoost(t, body, 2)
	for _, want := range []string{"Install the GitStack app on GitHub", "data-import-install", "notify_opener=1", "I already installed it", "gs repo import github owner/repo"} {
		if !strings.Contains(body, want) {
			t.Errorf("first run missing %q", want)
		}
	}
}

func TestImportConnectPage_Unconfigured(t *testing.T) {
	t.Parallel()
	base, sid := importPageFixture(t, uiserver.GitHubImportListing{}, func(o *uiserver.Options) { o.GitHubImportListing = nil })
	_, body := getImportPage(t, base, sid, "/-/import/github")
	if !strings.Contains(body, "GitHub import is not configured on this server.") {
		t.Fatal("unconfigured server not explained")
	}
}

func TestImportPage_SignedOutRedirects(t *testing.T) {
	t.Parallel()
	base, _ := importPageFixture(t, sampleImportListing(), nil)
	code, _ := getImportPage(t, base, "nope", "/-/import/github/choose")
	if code != http.StatusFound {
		t.Fatalf("signed-out status %d; want a redirect to sign in", code)
	}
}

func TestImportChoosePage(t *testing.T) {
	t.Parallel()
	base, sid := importPageFixture(t, sampleImportListing(), nil)
	code, body := getImportPage(t, base, sid, "/-/import/github/choose?repo=alice/dotfiles&repo=alice/photos")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{
		`data-import-group="alice"`, `src="https://avatars.githubusercontent.com/u/1?v=4"`, `data-max-repos="3"`, `data-used-repos="1"`, `data-pool="1073741824"`,
		`data-import-group="northwind"`, `data-new-org="true"`, "Created when you import, with you as owner",
		`value="alice/dotfiles" checked`, "Too large", "GitHub reports 1.8 GB. Free allows 500 MB per repository.",
		"Imported", "Not available yet", "Install or request",
		`action="/-/import/github/review"`, `data-import-continue`,
		`class="gs-check" data-import-select-all`, `class="gs-check" id="import-repo-0-0"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("choose page missing %q", want)
		}
	}
	assertOffsiteLinksSkipBoost(t, body, 1)
	if strings.Contains(body, "data-import-clear") || strings.Contains(body, "data-import-select-label") {
		t.Error("Choose still has the select label or the footer Clear")
	}
	// A blocked repository can't be selected, even when the query asks.
	if strings.Contains(body, `value="alice/photos" checked`) {
		t.Error("a too-large repository is checked")
	}
	if !strings.Contains(body, `value="alice/photos" disabled`) {
		t.Error("a too-large repository is selectable")
	}
	assertNoEmDash(t, body)
}

func TestImportChoosePage_ReconnectGoesToConnect(t *testing.T) {
	t.Parallel()
	base, sid := importPageFixture(t, uiserver.GitHubImportListing{Reconnect: true}, nil)
	code, _ := getImportPage(t, base, sid, "/-/import/github/choose")
	if code != http.StatusSeeOther {
		t.Fatalf("status %d; want a redirect to Connect", code)
	}
}
