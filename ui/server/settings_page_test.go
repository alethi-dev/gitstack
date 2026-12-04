package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/views"
)

// settingsViewer adds u (a fresh ULID when u.ULID is empty) and signs it in,
// returning the user's ULID and a session id for its cookie.
func settingsViewer(t *testing.T, opts server.Options, u users.User) (string, string) {
	t.Helper()
	if u.ULID == "" {
		u.ULID, _ = ulid.New()
	}
	if u.CreatedAt == "" {
		u.CreatedAt = "2026-05-22T00:00:00Z"
	}
	if u.DisplayName == "" {
		u.DisplayName = u.Handle
	}
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := "settings-session-" + u.ULID
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  u.ULID,
		CSRFToken: "csrf-settings",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	return u.ULID, sid
}

// settingsGet GETs path as the session sid (anonymous when sid is "") without
// following redirects, returning the status, Location, and body.
func settingsGet(t *testing.T, hs *httptest.Server, sid, path string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(body)
}

func TestSettings_AnonymousRedirectsToLogin(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	status, loc, _ := settingsGet(t, hs, "", "/settings")
	if status != http.StatusFound || loc != "/login?next=%2Fsettings" {
		t.Fatalf("GET /settings anon = %d %q; want 302 /login?next=%%2Fsettings", status, loc)
	}
}

// TestSettings_RetiredRoutesRedirectToSections pins that every retired
// per-tab settings URL lands on its section of the single page, and that a
// query string rides along.
func TestSettings_RetiredRoutesRedirectToSections(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	for path, want := range map[string]string{
		"/settings/github":                  "/settings#account",
		"/settings/devices":                 "/settings#devices",
		"/settings/invites":                 "/settings#invites",
		"/settings/billing":                 "/settings#billing",
		"/settings/billing?err=no_customer": "/settings?err=no_customer#billing",
		"/_feedback/mine":                   "/settings#feedback",
		"/settings/feedback":                "/settings#feedback",
		"/settings/github?x=1&y":            "/settings?x=1&y#account",
	} {
		status, loc, _ := settingsGet(t, hs, "", path)
		if status != http.StatusFound || loc != want {
			t.Errorf("GET %s = %d %q; want 302 %q", path, status, loc, want)
		}
	}
}

func TestSettings_AccountSection(t *testing.T) {
	t.Parallel()
	t.Run("connected, posting as you", func(t *testing.T) {
		_, hs, opts := githubSettingsServer(t)
		_, sid := settingsViewer(t, opts, users.User{
			Handle: "joel", GitHubLogin: "joel-gh", PostAsSelf: true,
			GitHubAppAccessToken: "enc:token",
		})
		status, _, html := settingsGet(t, hs, sid, "/settings")
		if status != http.StatusOK {
			t.Fatalf("status = %d; body=%s", status, html)
		}
		for _, want := range []string{
			`id="account"`,
			`data-github-connected`,
			`@joel-gh`,
			// Production's copy, unchanged.
			`Your GitHub connection, and how GitStack acts on GitHub for you.`,
			`Used to sign in, import repositories and sync pull requests.`,
			`role="switch"`,
			`aria-checked="true"`,
			`data-rail-off-status="Posting as the GitStack app"`,
			`Posting to GitHub as you`,
			`data-theme-set="light"`,
			`data-palette-set="vivid"`,
			`src="/static/settings.js`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("body missing %q", want)
			}
		}
		if strings.Contains(html, "<script>") || strings.Contains(html, "<script nonce") {
			t.Error("settings page carries an inline script; CSP blocks it")
		}
	})

	// A refused Connect GitHub comes back with ?err=: the Account section
	// says why, and the billing section does not take the code as its own.
	t.Run("connect refused", func(t *testing.T) {
		_, hs, opts := testutil.NewTestServer(t)
		_, sid := settingsViewer(t, opts, users.User{Handle: "joel", GitHubID: 4100, GitHubLogin: "joel-gh"})
		for code, want := range map[string]string{
			"github_account_mismatch": "GitHub authorized a different account from @joel-gh. Sign in to GitHub as @joel-gh, then connect again.",
			"github_account_taken":    "That GitHub account is connected to another GitStack account.",
		} {
			status, _, html := settingsGet(t, hs, sid, "/settings?err="+code)
			if status != http.StatusOK {
				t.Fatalf("%s: status = %d", code, status)
			}
			if !strings.Contains(html, "data-account-error") || !strings.Contains(html, want) {
				t.Errorf("%s: account notice missing %q", code, want)
			}
			if strings.Contains(html, "data-billing-error") {
				t.Errorf("%s: billing showed the account's code as its own error", code)
			}
		}
		if _, _, html := settingsGet(t, hs, sid, "/settings"); strings.Contains(html, "data-account-error") {
			t.Error("account notice shown with no ?err=")
		}
		if _, _, html := settingsGet(t, hs, sid, "/settings?err=no_customer"); strings.Contains(html, "data-account-error") {
			t.Error("account notice shown for billing's code")
		}
	})

	t.Run("not connected", func(t *testing.T) {
		_, hs, opts := githubSettingsServer(t)
		_, sid := settingsViewer(t, opts, users.User{Handle: "joel", PostAsSelf: true})
		status, _, html := settingsGet(t, hs, sid, "/settings")
		if status != http.StatusOK {
			t.Fatalf("status = %d; body=%s", status, html)
		}
		for _, want := range []string{
			`data-github-not-connected`,
			`Connect GitHub`,
			`href="/github/app/user/start?next=%2Fsettings"`,
			`Connect your GitHub account`,
			`GitHub not connected`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("body missing %q", want)
			}
		}
		// The switch is off and disabled: posting as yourself needs the
		// connection, whatever the stored flag says.
		i := strings.Index(html, `id="post-as-self"`)
		if i < 0 {
			t.Fatal("switch missing")
		}
		sw := html[i : strings.Index(html[i:], ">")+i]
		if !strings.Contains(sw, `aria-checked="false"`) || !strings.Contains(sw, "disabled") {
			t.Errorf("switch = %s; want aria-checked=false and disabled", sw)
		}
		if strings.Contains(html, "data-account-emails") {
			t.Error("emails row shown for a user with no verified emails")
		}
	})

	// Without the GitHub App nothing can connect: the section says GitHub
	// is not set up, offers no Connect (its start would answer 503), and
	// drops the posting switch.
	t.Run("no GitHub App", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			signIn bool
			use    string
		}{
			{"no GitHub at all", false, "This server is not set up for GitHub, so repository import and pull request sync are off."},
			{"GitHub sign-in only", true, "Used to sign in. This server is not set up to import repositories or sync pull requests."},
		} {
			_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) { o.GitHubOAuthEnabled = tc.signIn })
			_, sid := settingsViewer(t, opts, users.User{Handle: "joel", PostAsSelf: true, GitHubAppAccessToken: "enc:stale"})
			status, _, html := settingsGet(t, hs, sid, "/settings")
			if status != http.StatusOK {
				t.Fatalf("%s: status = %d; body=%s", tc.name, status, html)
			}
			for _, want := range []string{`data-github-unavailable`, tc.use, `GitHub not set up`, `Your account details and theme.`} {
				if !strings.Contains(html, want) {
					t.Errorf("%s: body missing %q", tc.name, want)
				}
			}
			for _, gone := range []string{`/github/app/user/start`, `Connect GitHub`, `id="post-as-self"`, `data-github-connected`, `GitHub not connected`} {
				if strings.Contains(html, gone) {
					t.Errorf("%s: body has %q", tc.name, gone)
				}
			}
		}
	})

	// The GitHub App without GitHub sign-in: Connect is offered, and the
	// row does not claim GitHub signs anyone in.
	t.Run("GitHub App, no GitHub sign-in", func(t *testing.T) {
		_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) { o.GitHubAppEnabled = true })
		_, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
		_, _, html := settingsGet(t, hs, sid, "/settings")
		for _, want := range []string{`Used to import repositories and sync pull requests.`, `Connect GitHub`, `GitHub not connected`} {
			if !strings.Contains(html, want) {
				t.Errorf("body missing %q", want)
			}
		}
	})

	t.Run("verified emails, the viewer's own only", func(t *testing.T) {
		_, hs, opts := testutil.NewTestServer(t)
		_, sid := settingsViewer(t, opts, users.User{Handle: "joel", GitHubID: 7, GitHubLogin: "joel"})
		settingsViewer(t, opts, users.User{Handle: "alice", GitHubID: 8, GitHubLogin: "alice"})
		for _, gh := range []users.GitHubProfile{
			{ID: 7, Login: "joel", VerifiedEmails: []string{"joel@work.example", "joel@home.example"}},
			{ID: 8, Login: "alice", VerifiedEmails: []string{"alice@work.example"}},
		} {
			if _, err := opts.Users.RefreshGitHub(context.Background(), gh); err != nil {
				t.Fatal(err)
			}
		}
		_, _, html := settingsGet(t, hs, sid, "/settings")
		for _, want := range []string{`data-account-emails`, `joel@home.example`, `joel@work.example`, `From GitHub`} {
			if !strings.Contains(html, want) {
				t.Errorf("body missing %q", want)
			}
		}
		if strings.Count(html, "data-account-email>") != 2 {
			t.Errorf("email rows = %d; want 2", strings.Count(html, "data-account-email>"))
		}
		if strings.Contains(html, "alice@work.example") {
			t.Error("another user's email leaked into the page")
		}
	})
}

// TestSettings_OrgLinksListManagedOrgs pins that the rail's organization
// shortcuts list only orgs whose settings page the viewer can open.
func TestSettings_OrgLinksListManagedOrgs(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	for org, role := range map[string]string{"acme": "owner", "beta": "admin", "gamma": "member"} {
		settingsOrg(t, opts, org, uid, role)
	}
	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{`href="/acme/-/settings"`, `href="/beta/-/settings"`} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if strings.Contains(html, `href="/gamma/-/settings"`) {
		t.Error("org link shown for an org the viewer only belongs to")
	}
}

// settingsOrg creates org and gives uid role in it.
func settingsOrg(t *testing.T, opts server.Options, org, uid, role string) {
	t.Helper()
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: org, GitHubOwner: org, DisplayName: org,
		CreatedByULID: uid, CreatedAt: "2026-07-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
		OrgHandle: org, UserULID: uid, Role: role, CreatedAt: "2026-07-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgMembers.Upsert: %v", err)
	}
}

// TestSettings_BillingSection pins the billing wiring: the sync-operation
// meter, and the owned-orgs panel listing only orgs the viewer OWNS.
func TestSettings_BillingSection(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.BillingState = func(_ context.Context, ns string) (views.BillingState, error) {
			if ns == "acme" {
				return views.BillingState{Tier: "pro", ManagedBy: "stripe", PeriodEnd: "November 2, 2026"}, nil
			}
			return views.BillingState{Tier: "free", ManagedBy: "manual", Seats: 1}, nil
		}
		o.NamespaceCounts = func(_ context.Context, ns string) views.NamespaceCounts {
			return views.NamespaceCounts{
				Seats:   views.CountUsage{Known: true, Used: "4", Limit: "10", Percent: 40},
				SyncOps: views.CountUsage{Known: true, Used: "3,120", Limit: "10k", Percent: 31},
			}
		}
	})
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	settingsOrg(t, opts, "acme", uid, "owner")
	settingsOrg(t, opts, "beta", uid, "admin")
	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{
		`data-count-usage="sync"`, "3,120 of 10k", "This month, resets ",
		`data-owned-org="acme"`, "4 of 10 seats, renews November 2, 2026",
		`id="settings-rail-billing"`, ">Free<",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if strings.Contains(html, `data-owned-org="beta"`) {
		t.Error("owned-orgs panel lists an org the viewer only administers")
	}
	if strings.Contains(html, `data-count-usage="seats"`) {
		t.Error("personal billing shows a seat row")
	}
}

// TestSettings_FeedbackSection pins the Feedback section: the viewer's own
// items only, with the tracker, and the htmx refresh path the dialog's
// HX-Trigger drives.
func TestSettings_FeedbackSection(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	other, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	ctx := context.Background()
	if _, err := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindFeature, Title: "Keyboard shortcuts", AuthorULID: uid}); err != nil {
		t.Fatal(err)
	}
	if _, err := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindBug, Title: "Someone else's bug", AuthorULID: other}); err != nil {
		t.Fatal(err)
	}

	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{
		`id="feedback"`, "Keyboard shortcuts", `data-feedback-stage="sent"`, "Open · ",
		`hx-trigger="gs-feedback-created from:body"`, `hx-get="/_feedback/panel"`, "1 open",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if strings.Contains(html, "Someone else") {
		t.Error("another user's feedback leaked into the section")
	}

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/settings/feedback", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	frag := string(body)
	if !strings.Contains(frag, `id="feedback"`) || !strings.Contains(frag, `id="settings-rail-feedback"`) || strings.Contains(frag, "<html") {
		t.Errorf("fragment = %s; want the section plus its oob rail entry", frag)
	}
}

// TestSettings_FeedbackVisibilityAndDelete pins each item's real visibility
// (not derived from kind), votes on public items only, View on board for
// public items, and the Delete button with its inline confirm.
func TestSettings_FeedbackVisibilityAndDelete(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	voter, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	ctx := context.Background()
	publicBug, err := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindBug, Title: "Public bug", AuthorULID: uid, Visibility: feedback.VisibilityPublic})
	if err != nil {
		t.Fatal(err)
	}
	privateBug, err := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindBug, Title: "Private bug", AuthorULID: uid})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opts.Feedback.Upvote(ctx, publicBug.ID, voter); err != nil {
		t.Fatal(err)
	}

	_, _, html := settingsGet(t, hs, sid, "/settings")
	item := func(id string) string {
		t.Helper()
		start := strings.Index(html, `data-feedback-item="`+id+`"`)
		if start < 0 {
			t.Fatalf("item %s missing", id)
		}
		end := strings.Index(html[start:], "</article>")
		return html[start : start+end]
	}
	pub, priv := item(publicBug.ID), item(privateBug.ID)
	for _, want := range []string{
		" · public", `aria-label="1 vote"`, "View on board",
		`href="/_feedback/board?kind=bug#feedback-` + publicBug.ID + `"`,
		`hx-post="/_feedback/` + publicBug.ID + `/delete"`, "data-settings-confirm-open",
		"It comes off the feedback board along with its 1 vote.",
	} {
		if !strings.Contains(pub, want) {
			t.Errorf("public item missing %q; item=%s", want, pub)
		}
	}
	for _, want := range []string{" · private", "Delete this report? This cannot be undone.", `hx-post="/_feedback/` + privateBug.ID + `/delete"`} {
		if !strings.Contains(priv, want) {
			t.Errorf("private item missing %q; item=%s", want, priv)
		}
	}
	for _, absent := range []string{"View on board", "vote"} {
		if strings.Contains(priv, absent) {
			t.Errorf("private item shows %q", absent)
		}
	}
	if !strings.Contains(html, `href="/_feedback/board"`) || !strings.Contains(html, "Feedback board") {
		t.Error("section header does not link the feedback board")
	}
}

// TestFeedbackCreate_TriggersSettingsRefresh pins the header the settings
// section listens for.
func TestFeedbackCreate_TriggersSettingsRefresh(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	form := url.Values{"kind": {"feature"}, "title": {"Dark mode for diffs"}}
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-settings")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("HX-Trigger"); got != "gs-feedback-created" {
		t.Errorf("HX-Trigger = %q; want gs-feedback-created", got)
	}
}

// githubSettingsServer is a test server shaped like production: GitHub
// sign-in and the GitHub App both configured.
func githubSettingsServer(t *testing.T) (chi.Router, *httptest.Server, server.Options) {
	t.Helper()
	return testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.GitHubAppEnabled, o.GitHubOAuthEnabled = true, true
	})
}
