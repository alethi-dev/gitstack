package server_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// selfHostFixture is a server without GITSTACK_HOSTED, with alice signed
// in: the base URL and her session id.
func selfHostFixture(t *testing.T) (string, string) {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.Hosted = false
		opts.Changelog = changelogEntries()
		opts.ChangelogNow = func() time.Time { return changelogNow }
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return hs.URL, sid
}

// TestSelfHost_ServesNoSite: a self-host's / sends a signed-out visitor to
// sign in and a signed-in one to their dashboard, and the site's pages are
// not served.
func TestSelfHost_ServesNoSite(t *testing.T) {
	t.Parallel()
	base, sid := selfHostFixture(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct{ sid, want string }{{"", "/login"}, {sid, "/alice"}} {
		req, _ := http.NewRequest(http.MethodGet, base+"/", nil)
		if tc.sid != "" {
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: tc.sid})
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != tc.want {
			t.Errorf("GET / (session %q) = %d Location=%q; want 302 %s", tc.sid, resp.StatusCode, resp.Header.Get("Location"), tc.want)
		}
	}
	// Each falls through to the namespace and repo routes: a 404, or for
	// an unknown repo a redirect to sign in.
	for _, path := range []string{"/marketing", "/changelog", "/changelog.xml", "/terms", "/privacy", "/docs", views.DocsHomeHref(), "/blog", "/go/x"} {
		resp, err := client.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("GET %s = %d Location=%q on a self-host; want 404 or sign-in", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

// TestSelfHost_ConsoleLinksTheHostedSite: the console's links to the docs
// and the changelog open on gitstack.sh, since a self-host serves neither.
func TestSelfHost_ConsoleLinksTheHostedSite(t *testing.T) {
	t.Parallel()
	base, sid := selfHostFixture(t)

	resp, body := siteGet(t, base+"/alice", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /alice = %d", resp.StatusCode)
	}
	if want := `href="` + views.SiteOrigin + views.DocsHomeHref() + `"`; !strings.Contains(body, want) {
		t.Errorf("console page lacks the docs link %s", want)
	}
	if strings.Contains(body, `href="`+views.DocsHomeHref()+`"`) {
		t.Errorf("console page links the docs on this server")
	}

	resp, body = siteGet(t, base+"/-/nav/whats-new", sid)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /-/nav/whats-new = %d", resp.StatusCode)
	}
	if want := `href="` + views.SiteOrigin + `/changelog"`; !strings.Contains(body, want) {
		t.Errorf("What's new lacks the full changelog link %s:\n%s", want, body)
	}

	resp, _ = postForm(t, base, "/-/changelog/seen?then=changelog", sid, "csrf-fixture-token", url.Values{}, true)
	if got, want := resp.Header.Get("HX-Redirect"), views.SiteOrigin+"/changelog"; got != want {
		t.Errorf("seen then changelog HX-Redirect = %q; want %q", got, want)
	}
}

// TestSetupOpenSendsEveryVisitorToSetup: while the server has no users,
// / and /login go to the setup wizard.
func TestSetupOpenSendsEveryVisitorToSetup(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.Hosted = false
		opts.SetupOpen = func(*http.Request) bool { return true }
	})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/", "/login"} {
		resp, err := client.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/setup" {
			t.Errorf("GET %s = %d %q; want 302 /setup", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}
