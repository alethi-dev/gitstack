package server_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The admin user page over the real admin providers: the JSON API's server
// built on the same stores and database, as production wires it.

// adminLive is the console over the real admin providers.
type adminLive struct {
	hs   *httptest.Server
	opts server.Options
	api  *httpapi.Server
	cfg  *config.Config
	db   *sql.DB
}

func newAdminLive(t *testing.T, configure func(*server.Options)) adminLive {
	t.Helper()
	var api *httpapi.Server
	var appDB *sql.DB
	cfg := &config.Config{}
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *server.Options, sqlDB *sql.DB) {
		var err error
		appDB = sqlDB
		cfg.RepoRoot = o.RepoRoot
		api, err = httpapi.New(cfg, "", o.Users, o.Repos, o.Sessions, o.Devices, o.Bus)
		if err != nil {
			t.Fatalf("httpapi.New: %v", err)
		}
		api.WithAdminDB(sqlDB)
		o.AdminUsers = api.AdminListUsers
		o.AdminUserDetail = api.AdminUserDetail
		o.AdminSetUserAccess = api.AdminSetUserAccess
		o.AdminSignOutUser = api.AdminSignOutUser
		o.Audit = api.RecordAuditAs
		o.ContactEmails = contactemail.New(sqlDB, o.Users)
		o.SignInMethods = func() methods.Set { return methods.NewSet(adminGitHubMethod{pageMethod{"github", "GitHub"}}) }
		if configure != nil {
			configure(o)
		}
	})
	return adminLive{hs: hs, opts: opts, api: api, cfg: cfg, db: appDB}
}

// adminGitHubMethod is a server whose only method is GitHub: a passkey or
// single sign-on identity does not work on it.
type adminGitHubMethod struct{ pageMethod }

func (adminGitHubMethod) Works(id users.Identity) bool { return id.Method == users.MethodGitHub }

// adminLiveUser makes a GitHub account with handle (GitHub id gh) and
// returns it.
func adminLiveUser(t *testing.T, opts server.Options, handle string, gh int64) *users.User {
	t.Helper()
	u, err := opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: gh, Login: handle + "-gh"}, handle, ""))
	if err != nil {
		t.Fatalf("Create %s: %v", handle, err)
	}
	return u
}

func adminDetailDoc(t *testing.T, url string, cookie *http.Cookie) htmltest.Node {
	t.Helper()
	return htmltest.Parse(t, adminGetHTML(t, url, cookie))
}

// The user page lists the account's sign-in methods with their dates and
// state, its live sessions (the viewer's own and a recovery one marked),
// and the commit identity its server-written commits carry.
func TestAdminUserDetailSignIn(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	_, adminCookie := seedFeedbackAdmin(t, live.opts)
	nora := adminLiveUser(t, live.opts, "nora", 7001)
	for _, id := range []users.Identity{
		{UserULID: nora.ULID, Method: users.MethodPasskey, Provider: "old.example", Subject: "k1", Name: "Laptop"},
		{UserULID: nora.ULID, Method: users.MethodOIDC, Provider: "https://sso.example", Subject: "s1", Name: "nora.l"},
	} {
		if err := live.opts.Users.AddIdentity(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := live.opts.Users.TouchIdentity(ctx, users.MethodGitHub, "", "7001"); err != nil {
		t.Fatal(err)
	}
	live.opts.Sessions.Put(ctx, "nora-browser", sessions.Session{UserULID: nora.ULID, ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now().Add(-3 * time.Hour)})
	live.opts.Sessions.Put(ctx, "nora-recovery", sessions.Session{UserULID: nora.ULID, ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now(), Restricted: sessions.RestrictedRecovery})
	if err := live.opts.Users.SetCommitIdentity(ctx, nora.ULID, "Nora L", users.NoreplyEmail("nora", "localhost")); err != nil {
		t.Fatal(err)
	}

	doc := adminDetailDoc(t, live.hs.URL+"/admin/users/nora", adminCookie)
	doc.AssertText(`[data-admin-sign-in-row="github"] [data-admin-sign-in-label]`, "GitHub")
	doc.AssertText(`[data-admin-sign-in-row="github"] [data-admin-sign-in-name]`, "@nora-gh")
	if title := doc.One(`[data-admin-sign-in-row="github"]`).Attr("title"); !strings.HasSuffix(title, ", last used just now") {
		t.Errorf("github title = %q; want when it was last used", title)
	}
	doc.AssertText(`[data-admin-sign-in-row="passkey"] [data-admin-sign-in-name]`, "Laptop")
	doc.AssertText(`[data-admin-sign-in-row="passkey"] [data-admin-sign-in-for]`, "for old.example")
	if title := doc.One(`[data-admin-sign-in-row="passkey"]`).Attr("title"); !strings.HasSuffix(title, ", last used never") {
		t.Errorf("passkey title = %q; want never used", title)
	}
	doc.Assert(`[data-admin-sign-in-row="passkey"] [data-admin-sign-in-unavailable]`,
		`[data-admin-sign-in-row="oidc"] [data-admin-sign-in-unavailable]`)
	doc.AssertNone(`[data-admin-sign-in-row="github"] [data-admin-sign-in-unavailable]`)
	doc.AssertText(`[data-admin-sign-in-row="oidc"] [data-admin-sign-in-label]`, "Single sign-on")
	// Sessions share a section with the devices; nora has no device.
	if n := doc.Count(`#user-devices [data-admin-session]`); n != 2 {
		t.Fatalf("sessions = %d; want 2", n)
	}
	doc.Assert(`[data-admin-session]:first-child [data-admin-session-recovery]`, `#user-devices [data-admin-action="sign-out"]`)
	doc.AssertNone(`[data-admin-session-current]`)
	doc.AssertText(`[data-admin-commit] [data-admin-row-sub]`, "Nora L <nora@users.noreply.localhost>")
	doc.AssertText(`[data-admin-commit-kind]`, "GitStack noreply, chosen")
	doc.AssertText(`[data-admin-fact="disabled"] [data-admin-fact-value]`, "Enabled")
	doc.AssertText(`[data-admin-fact="admin"] [data-admin-fact-value]`, "No")

	// The viewing admin's own page marks this browser.
	self := adminDetailDoc(t, live.hs.URL+"/admin/users/feedback-admin", adminCookie)
	self.Assert(`[data-admin-session-current]`, `[data-admin-sign-in-empty]`)
	self.AssertText(`[data-admin-commit-kind]`, "GitStack noreply, default")
}

// The contact email shows confirmed when it is one of the account's
// verified addresses, unconfirmed when only the account email names it.
func TestAdminUserDetailContactEmail(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	_, adminCookie := seedFeedbackAdmin(t, live.opts)
	nora := adminLiveUser(t, live.opts, "nora", 7601)
	if err := live.opts.Users.SetGitHubEmails(ctx, nora.ULID, 7601, "nora@example.com", []string{"nora@example.com"}); err != nil {
		t.Fatal(err)
	}
	pat := adminLiveUser(t, live.opts, "pat", 7602)
	pat.Email = "pat@example.com"
	if err := live.opts.Users.Update(ctx, *pat); err != nil {
		t.Fatal(err)
	}

	doc := adminDetailDoc(t, live.hs.URL+"/admin/users/nora", adminCookie)
	doc.AssertText(`[data-admin-email] [data-admin-row-sub]`, "nora@example.com")
	doc.Assert(`[data-admin-email-confirmed]`)
	doc = adminDetailDoc(t, live.hs.URL+"/admin/users/pat", adminCookie)
	doc.AssertText(`[data-admin-email] [data-admin-row-sub]`, "pat@example.com")
	doc.Assert(`[data-admin-email-unconfirmed]`)
}

// adminPost posts an action as the page does: htmx, with the session's
// CSRF header (the seeded sessions' token).
func adminPost(t *testing.T, url string, cookie *http.Cookie) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, nil)
	req.Header.Set("X-CSRF-Token", "csrf-feedback")
	req.Header.Set("HX-Request", "true")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// lastAudit is the newest audit row.
func lastAudit(t *testing.T, live adminLive) adminstate.AuditEntry {
	t.Helper()
	rows, err := adminstate.ListAudit(context.Background(), db.New(live.db), adminstate.AuditFilter{Limit: 1})
	if err != nil || len(rows) == 0 {
		t.Fatalf("ListAudit = %v, %v", rows, err)
	}
	return rows[0]
}

// Each action changes the account, answers the page's body with the new
// state, and writes the JSON API's audit row as the acting admin.
func TestAdminUserActions(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	_, adminCookie := seedFeedbackAdmin(t, live.opts)
	nora := adminLiveUser(t, live.opts, "nora", 7101)
	base := live.hs.URL + "/admin/users/nora/"
	signedIn := func() {
		live.opts.Sessions.Put(ctx, "nora-browser", sessions.Session{UserULID: nora.ULID, ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
	}
	reload := func() *users.User {
		u, _ := live.opts.Users.ByULID(ctx, nora.ULID)
		return u
	}

	// The page offers what applies: Make admin, Disable, Sign out.
	signedIn()
	doc := adminDetailDoc(t, live.hs.URL+"/admin/users/nora", adminCookie)
	doc.Assert(`[data-admin-action="make-admin"] form[hx-post="/admin/users/nora/make-admin"]`,
		`[data-admin-action="disable"]`, `[data-admin-action="sign-out"]`)
	doc.AssertNone(`[data-admin-action="remove-admin"]`, `[data-admin-action="enable"]`, `details[open]`)
	// htmx only: a plain form post could not carry the CSRF header.
	doc.AssertNone(`#admin-user-detail form[method]`, `#admin-user-detail form[action]`)

	for _, step := range []struct {
		action, audit, args string
		check               func(*users.User) bool
	}{
		{"make-admin", "user.patch", `{"is_admin":true}`, func(u *users.User) bool { return u.IsAdmin }},
		{"remove-admin", "user.patch", `{"is_admin":false}`, func(u *users.User) bool { return !u.IsAdmin }},
		{"disable", "user.patch", `{"disabled":true}`, func(u *users.User) bool { return u.Disabled }},
		{"enable", "user.patch", `{"disabled":false}`, func(u *users.User) bool { return !u.Disabled }},
		{"sign-out", "user.logout", "", func(u *users.User) bool { return !u.Disabled }},
	} {
		signedIn()
		res, body := adminPost(t, base+step.action, adminCookie)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d; body=%s", step.action, res.StatusCode, body)
		}
		frag := htmltest.Parse(t, body)
		frag.Assert(`#admin-user-detail`)
		frag.AssertNone(`[data-admin-action-error]`)
		if !step.check(reload()) {
			t.Fatalf("%s: nora = %+v", step.action, reload())
		}
		a := lastAudit(t, live)
		if a.Action != step.audit || a.Actor != "feedback-admin" || a.TargetID != "nora" || a.Args != step.args {
			t.Fatalf("%s: audit = %+v; want %s %s by feedback-admin", step.action, a, step.audit, step.args)
		}
		// Disabling and signing out sign nora out of the browser.
		_, stillIn := live.opts.Sessions.Get(context.Background(), "nora-browser")
		if wantOut := step.action == "disable" || step.action == "sign-out"; stillIn == wantOut {
			t.Fatalf("%s: nora's session kept = %v", step.action, stillIn)
		}
	}
}

// The guards answer on the page and change nothing: an admin's own account
// cannot be disabled or demoted (and the page does not offer it), an
// account GITSTACK_ADMIN_ACCOUNTS lists keeps its admin.
func TestAdminUserActionRefusals(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	adminULID, adminCookie := seedFeedbackAdmin(t, live.opts)

	self := adminDetailDoc(t, live.hs.URL+"/admin/users/feedback-admin", adminCookie)
	self.AssertNone(`[data-admin-action="remove-admin"]`, `[data-admin-action="disable"]`)
	self.AssertText(`[data-admin-action="sign-out"] form span`, "Sign out your other browsers and every gs device?")
	for _, action := range []string{"disable", "remove-admin"} {
		_, body := adminPost(t, live.hs.URL+"/admin/users/feedback-admin/"+action, adminCookie)
		htmltest.Parse(t, body).AssertText(`[data-admin-action-error]`, "You can't disable your own account or remove your own admin access.")
	}
	if me, _ := live.opts.Users.ByULID(ctx, adminULID); !me.ActiveAdmin() {
		t.Fatalf("the acting admin = %+v; want an active admin", me)
	}
	// Signing yourself out everywhere keeps this browser.
	if res, _ := adminPost(t, live.hs.URL+"/admin/users/feedback-admin/sign-out", adminCookie); res.StatusCode != http.StatusOK {
		t.Fatalf("self sign-out = %d", res.StatusCode)
	}
	if _, ok := live.opts.Sessions.Get(context.Background(), adminCookie.Value); !ok {
		t.Fatal("self sign-out signed this browser out")
	}

	vic := adminLiveUser(t, live.opts, "vic", 7201)
	yes := true
	if _, err := live.opts.Users.SetAccess(ctx, vic.ULID, users.AccessChange{Admin: &yes}); err != nil {
		t.Fatal(err)
	}
	live.cfg.Auth.AdminULIDs = []string{vic.ULID}
	_, body := adminPost(t, live.hs.URL+"/admin/users/vic/remove-admin", adminCookie)
	htmltest.Parse(t, body).AssertText(`[data-admin-action-error]`,
		"GITSTACK_ADMIN_ACCOUNTS lists this account, so it would be an admin again at its next sign-in. Remove it there first.")
	if v, _ := live.opts.Users.ByULID(ctx, vic.ULID); !v.IsAdmin {
		t.Fatal("vic lost admin")
	}
}

// Two admins removing each other at once: the last-admin guard lets one
// go, so an admin who can sign in is always left. The other is refused on
// its page, or, when the first finished before it began, is no admin any
// more and gets the console's 404.
func TestAdminUserActionLastAdminRace(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	refusals := 0
	for i := range 8 {
		a, ac := seedFeedbackUserWithHandle(t, live.opts, fmt.Sprintf("ada%d", i), true)
		b, bc := seedFeedbackUserWithHandle(t, live.opts, fmt.Sprintf("bea%d", i), true)
		var codes [2]int
		var bodies [2]string
		dbtest.Together(
			func() {
				res, body := adminPost(t, live.hs.URL+fmt.Sprintf("/admin/users/bea%d/remove-admin", i), ac)
				codes[0], bodies[0] = res.StatusCode, body
			},
			func() {
				res, body := adminPost(t, live.hs.URL+fmt.Sprintf("/admin/users/ada%d/remove-admin", i), bc)
				codes[1], bodies[1] = res.StatusCode, body
			},
		)
		done := 0
		for j, body := range bodies {
			switch {
			case strings.Contains(body, "That would leave no admin who can sign in."):
				refusals++
			case codes[j] == http.StatusNotFound:
			case codes[j] == http.StatusOK && strings.Contains(body, `id="admin-user-detail"`):
				done++
			default:
				t.Fatalf("round %d: answer %d %s", i, codes[j], body)
			}
		}
		left := 0
		for _, uid := range []string{a, b} {
			if u, _ := live.opts.Users.ByULID(ctx, uid); u.IsAdmin {
				left++
				// Out of the race, so the next round's pair are the only
				// admins. Past the last-admin guard on purpose.
				if _, err := db.New(live.db).SetUserAccess(ctx, db.SetUserAccessParams{IsAdmin: false, Disabled: u.Disabled, ULID: uid}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if left != 1 || done != 1 {
			t.Fatalf("round %d: %d demoted, %d admins left; want 1 and 1", i, done, left)
		}
	}
	t.Logf("%d of 8 rounds met in the guard", refusals)
}

// A sign-in older than sessions.RecentAuth goes to re-authenticate first
// and comes back with the action's confirm open; nothing changes.
func TestAdminUserActionNeedsARecentSignIn(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	adminULID, _ := seedFeedbackAdmin(t, live.opts)
	live.opts.Sessions.Put(ctx, "stale-admin", sessions.Session{UserULID: adminULID, CSRFToken: "csrf-feedback",
		ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now().Add(-time.Hour)})
	stale := &http.Cookie{Name: sessions.CookieName, Value: "stale-admin"}
	nora := adminLiveUser(t, live.opts, "nora", 7301)

	res, _ := adminPost(t, live.hs.URL+"/admin/users/nora/disable", stale)
	if got, want := res.Header.Get("HX-Redirect"), "/login/reauth?next="+url.QueryEscape("/admin/users/nora?confirm=disable"); got != want {
		t.Fatalf("HX-Redirect = %q; want %q", got, want)
	}
	if u, _ := live.opts.Users.ByULID(ctx, nora.ULID); u.Disabled {
		t.Fatal("a stale session disabled nora")
	}
	doc := adminDetailDoc(t, live.hs.URL+"/admin/users/nora?confirm=disable", stale)
	doc.Assert(`details[open][data-admin-action="disable"]`)
	if n := doc.Count(`details[open]`); n != 1 {
		t.Fatalf("%d confirms open; want 1", n)
	}
}

// Only a site admin reaches the actions: anyone else gets the console's
// 404 and changes nothing. An unknown action or account is 404 too.
func TestAdminUserActionsRequireAdmin(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	_, memberCookie := seedFeedbackUser(t, live.opts)
	_, adminCookie := seedFeedbackAdmin(t, live.opts)
	nora := adminLiveUser(t, live.opts, "nora", 7401)
	for _, cookie := range []*http.Cookie{nil, memberCookie} {
		for _, action := range []string{"make-admin", "disable", "sign-out"} {
			if res, _ := adminPost(t, live.hs.URL+"/admin/users/nora/"+action, cookie); res.StatusCode != http.StatusNotFound {
				t.Fatalf("%s by %v = %d; want 404", action, cookie, res.StatusCode)
			}
		}
	}
	if u, _ := live.opts.Users.ByULID(ctx, nora.ULID); u.IsAdmin || u.Disabled {
		t.Fatalf("nora = %+v; want untouched", u)
	}
	for _, path := range []string{"/admin/users/nora/delete", "/admin/users/nobody/disable"} {
		if res, _ := adminPost(t, live.hs.URL+path, adminCookie); res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %d; want 404", path, res.StatusCode)
		}
	}
}

// Without the writes wired (a server with no admin database) the page
// offers no actions.
func TestAdminUserActionsOffWithoutTheWrites(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, func(o *server.Options) { o.AdminSetUserAccess, o.AdminSignOutUser = nil, nil })
	_, adminCookie := seedFeedbackAdmin(t, live.opts)
	adminLiveUser(t, live.opts, "nora", 7501)
	adminDetailDoc(t, live.hs.URL+"/admin/users/nora", adminCookie).AssertNone(`[data-admin-action]`)
}

// The user page counts the account's recovery codes and never shows one.
func TestAdminUserDetailRecoveryCodes(t *testing.T) {
	t.Parallel()
	live := newAdminLive(t, nil)
	ctx := context.Background()
	_, adminCookie := seedFeedbackAdmin(t, live.opts)
	nora := adminLiveUser(t, live.opts, "nora", 7101)

	doc := adminDetailDoc(t, live.hs.URL+"/admin/users/nora", adminCookie)
	doc.AssertText(`[data-admin-recovery-codes]`, "none")

	store := recoverycodes.NewStore(live.db)
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(ctx, nora.ULID, codes); err != nil {
		t.Fatal(err)
	}
	for _, c := range codes[:3] {
		if _, err := store.Use(ctx, nora.ULID, c); err != nil {
			t.Fatal(err)
		}
	}
	html := adminGetHTML(t, live.hs.URL+"/admin/users/nora", adminCookie)
	doc = htmltest.Parse(t, html)
	doc.AssertText(`[data-admin-recovery-codes]`, "7 of 10 left")
	if title := doc.One(`[data-admin-recovery-codes]`).Attr("title"); !strings.HasPrefix(title, "made ") {
		t.Errorf("title = %q, want when the set was made", title)
	}
	for _, c := range codes {
		if strings.Contains(html, c) {
			t.Fatalf("the page shows code %s", c)
		}
	}
}
