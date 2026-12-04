package server_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// changelogNow is the fixed clock the changelog fixtures judge dates by: a
// Friday, so Monday 2026-09-28 starts "this week".
var changelogNow = time.Date(2026, 10, 2, 15, 0, 0, 0, time.UTC)

func changelogDay(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC)
}

// changelogEntries is three entries, newest first: a highlighted web+cli
// entry this week, a cli fix this week, and a web entry two weeks back.
func changelogEntries() []changelog.Entry {
	return []changelog.Entry{
		{Slug: "stack-bases", Title: "Stacks can land into any branch", Date: changelogDay(10, 1),
			Summary: "Start a stack on a release branch.", Surface: changelog.SurfaceBoth, GSVersion: "0.7.0",
			Highlight: true, Link: "/docs/reviews", LinkLabel: "Retargeting docs"},
		{Slug: "sync-fix", Title: "Retargeted stacks sync cleanly", Date: changelogDay(9, 30),
			Summary: "gs sync adopts a retargeted stack.", Surface: changelog.SurfaceCLI, GSVersion: "0.7.1", Fix: true},
		{Slug: "top-bar", Title: "A new top bar", Date: changelogDay(9, 18),
			Summary: "Search from any page.", Surface: changelog.SurfaceWeb},
	}
}

// changelogFixture boots a server with the fixture entries and clock and
// one user, alice, created at createdAt and last seeing the changelog at
// seenAt ("" for never). It returns the base URL and alice's session id.
func changelogFixture(t *testing.T, createdAt, seenAt string) (string, string, uiserver.Options) {
	t.Helper()
	return changelogFixtureAt(t, changelogNow, createdAt, seenAt)
}

// changelogFixtureAt is changelogFixture with the clock at now.
func changelogFixtureAt(t *testing.T, now time.Time, createdAt, seenAt string) (string, string, uiserver.Options) {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.Changelog = changelogEntries()
		opts.ChangelogNow = func() time.Time { return now }
	})
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: createdAt}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	if seenAt != "" {
		if err := opts.Users.SetChangelogSeenAt(context.Background(), uid, seenAt); err != nil {
			t.Fatalf("SetChangelogSeenAt: %v", err)
		}
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return hs.URL, sid, opts
}

// TestChangelogSeen_RecordsNowAndClearsTheDot: the endpoint stamps the
// viewer's seen time and answers with the dot and count cleared out of
// band; a signed-out request is refused.
func TestChangelogSeen_RecordsNowAndClearsTheDot(t *testing.T) {
	t.Parallel()
	base, sid, opts := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	before := time.Now().UTC().Add(-time.Second)
	resp, body := postForm(t, base, "/-/changelog/seen", sid, "csrf-fixture-token", url.Values{}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	assertContainsEach(t, body, `id="nav-changelog-dot"`, `id="nav-changelog-count"`,
		`id="nav-changelog-dot-account"`, `id="nav-changelog-count-account"`, `hx-swap-oob="true"`)
	if got := resp.Header.Get("HX-Redirect"); got != "" {
		t.Errorf("plain seen POST redirected to %q", got)
	}
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	seen, err := time.Parse(time.RFC3339, alice.ChangelogSeenAt)
	if err != nil || seen.Before(before) {
		t.Fatalf("ChangelogSeenAt = %q (%v); want a time at or after %s", alice.ChangelogSeenAt, err, before)
	}

	resp, _ = postForm(t, base, "/-/changelog/seen", "", "", url.Values{}, true)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed-out status = %d; want 401", resp.StatusCode)
	}
}

// The account menu's row asks for /changelog after the seen POST; only that
// fixed destination is honored.
func TestChangelogSeen_ThenChangelogRedirects(t *testing.T) {
	t.Parallel()
	base, sid, _ := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	for then, want := range map[string]string{
		"changelog":              "/changelog",
		"https://evil.example/x": "",
		"/settings":              "",
	} {
		resp, body := postForm(t, base, "/-/changelog/seen?then="+url.QueryEscape(then), sid, "csrf-fixture-token", url.Values{}, true)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("then=%q: status %d: %s", then, resp.StatusCode, body)
		}
		if got := resp.Header.Get("HX-Redirect"); got != want {
			t.Errorf("then=%q: HX-Redirect = %q; want %q", then, got, want)
		}
	}
}

// The help menu counts entries dated after the seen time, and an account
// that never opened the changelog counts from its creation.
func TestChangelogUnreadCount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, created, seen string
		want                int
	}{
		{"never seen, old account", "2026-05-22T00:00:00Z", "", 3},
		{"never seen, new account", "2026-09-30T12:00:00Z", "", 1},
		{"seen mid-week", "2026-05-22T00:00:00Z", "2026-09-29T08:00:00Z", 2},
		{"seen after everything", "2026-05-22T00:00:00Z", "2026-10-02T09:00:00Z", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, sid, _ := changelogFixture(t, tc.created, tc.seen)
			_, body := navGet(t, base+"/settings", sid)
			if tc.want == 0 {
				if strings.Contains(body, "data-changelog-dot") || strings.Contains(body, "data-changelog-count") {
					t.Fatalf("nothing unread, but the page carries a dot or count")
				}
				return
			}
			assertContainsEach(t, body,
				`data-changelog-dot="`+itoa(tc.want)+`"`,
				`data-changelog-count="`+itoa(tc.want)+`"`,
			)
		})
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// The panel groups entries by week, marks the unread ones, tags each, and
// posts the seen mark as it loads only while something is unread. Reading
// it changes nothing by itself.
func TestNavWhatsNew_Panel(t *testing.T) {
	t.Parallel()
	base, sid, opts := changelogFixture(t, "2026-05-22T00:00:00Z", "2026-09-30T12:00:00Z")
	status, body := navGet(t, base+"/-/nav/whats-new", sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertContainsEach(t, body,
		`>This week</h3>`, `>Earlier</h3>`,
		`data-whats-new-entry="stack-bases" data-surface="both"`,
		`data-whats-new-entry="sync-fix" data-surface="cli"`,
		`data-whats-new-entry="top-bar" data-surface="web"`,
		`datetime="2026-10-01">Oct 1</time>`,
		`>CLI 0.7.0</span>`, `>CLI 0.7.1</span>`, `>Fix</span>`, `>Web</span>`,
		`href="/docs/reviews" hx-boost="false">Retargeting docs</a>`,
		// Each entry opens its own anchor on the full changelog.
		`href="/changelog#stack-bases" hx-boost="false" data-whats-new-entry-link>`,
		`href="/changelog" hx-boost="false"`,
		`role="radiogroup"`, `data-whats-new-filter="cli"`,
		`hx-post="/-/changelog/seen" hx-trigger="load"`,
		`data-copy-debug-info`, `aria-label="Copy debug info"`, `data-whats-new-build>dev</span>`,
	)
	if n := strings.Count(body, "data-whats-new-unread"); n != 1 {
		t.Errorf("unread entries = %d; want 1 (only stack-bases is after the seen mark)", n)
	}
	if strings.Contains(body, ">Last week</h3>") {
		t.Error("no entry falls in last week, but the panel has the group")
	}
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	if alice.ChangelogSeenAt != "2026-09-30T12:00:00Z" {
		t.Errorf("GET moved the seen mark to %q", alice.ChangelogSeenAt)
	}

	// All read: no seen post, no unread dots.
	base, sid, _ = changelogFixture(t, "2026-05-22T00:00:00Z", "2026-10-02T09:00:00Z")
	_, body = navGet(t, base+"/-/nav/whats-new", sid)
	if strings.Contains(body, "/-/changelog/seen") || strings.Contains(body, "data-whats-new-unread") {
		t.Errorf("all-read panel still marks entries unread:\n%s", body)
	}

	if status, _ := navGet(t, base+"/-/nav/whats-new", ""); status != http.StatusUnauthorized {
		t.Errorf("signed-out status = %d; want 401", status)
	}
}

// The launch card shows only on the dashboard and repo homes, only for a
// highlighted entry the viewer has not seen, that is newer than their
// account, and under two weeks old.
func TestChangelogLaunchCard(t *testing.T) {
	t.Parallel()
	const card = `data-changelog-card="stack-bases"`
	pages := func(t *testing.T, base, sid string, opts uiserver.Options) map[string]string {
		t.Helper()
		alice, _ := opts.Users.ByHandle(context.Background(), "alice")
		testutil.MustRegisterRepo(t, opts, "alice", "app", alice.ULID)
		out := map[string]string{}
		for _, path := range []string{"/alice", "/alice/app", "/settings", "/alice/app/stacks", "/_feedback/board"} {
			status, body := navGet(t, base+path, sid)
			if status != http.StatusOK {
				t.Fatalf("GET %s: status %d", path, status)
			}
			out[path] = body
		}
		return out
	}

	base, sid, opts := changelogFixture(t, "2026-05-22T00:00:00Z", "")
	got := pages(t, base, sid, opts)
	for _, path := range []string{"/alice", "/alice/app"} {
		assertContainsEach(t, got[path], card,
			`>Stacks can land into any branch</h2>`,
			`datetime="2026-10-01">Oct 1</time>`,
			`aria-label="Dismiss"`,
			`data-whats-new-href="/changelog#stack-bases"`,
			`hx-post="/-/changelog/seen"`, `hx-swap="delete"`,
		)
	}
	for _, path := range []string{"/settings", "/alice/app/stacks", "/_feedback/board"} {
		if strings.Contains(got[path], card) {
			t.Errorf("%s shows the launch card; only the dashboard and repo home may", path)
		}
	}

	for _, tc := range []struct {
		name, created, seen string
		now                 time.Time
	}{
		{"already seen", "2026-05-22T00:00:00Z", "2026-10-01T09:00:00Z", changelogNow},
		{"account newer than the entry", "2026-10-01T12:00:00Z", "", changelogNow},
		{"entry two weeks old", "2026-05-22T00:00:00Z", "", changelogDay(10, 15)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, sid, _ := changelogFixtureAt(t, tc.now, tc.created, tc.seen)
			_, body := navGet(t, base+"/alice", sid)
			if strings.Contains(body, "data-changelog-card") {
				t.Errorf("dashboard shows the launch card")
			}
		})
	}

	// Dismissing marks the changelog seen, and the card stays gone.
	base, sid, _ = changelogFixture(t, "2026-05-22T00:00:00Z", "")
	if resp, body := postForm(t, base, "/-/changelog/seen", sid, "csrf-fixture-token", url.Values{}, true); resp.StatusCode != http.StatusOK {
		t.Fatalf("seen: status %d: %s", resp.StatusCode, body)
	}
	if _, body := navGet(t, base+"/alice", sid); strings.Contains(body, "data-changelog-card") {
		t.Error("the card is back after it was dismissed")
	}
}
