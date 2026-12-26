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
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// signInAudit records the audit rows a test server writes.
type signInAudit struct {
	mu   sync.Mutex
	rows []string
	args []map[string]any
}

func (a *signInAudit) record(_ context.Context, actor, action, targetType, targetID string, args map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, actor+" "+action+" "+targetType+":"+targetID)
	a.args = append(a.args, args)
}

// signInServer is a test server offering GitHub and passkeys (a stand-in
// for each: the section only asks a method its name, label and whether an
// identity works), auditing into the returned recorder.
func signInServer(t *testing.T) (*httptest.Server, server.Options, *signInAudit) {
	t.Helper()
	audit := &signInAudit{}
	set := methods.NewSet(pageMethod{"github", "GitHub"}, pageMethod{"passkey", "Passkey"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
		o.Audit = audit.record
	})
	return hs, opts, audit
}

// signInUser adds handle, who signs in with GitHub account ghID, and signs
// it in; authedAt is the session's last sign-in.
func signInUser(t *testing.T, opts server.Options, handle string, ghID int64, authedAt time.Time) (*users.User, string) {
	t.Helper()
	u, err := opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: ghID, Login: handle + "-gh"}, handle, ""))
	if err != nil {
		t.Fatal(err)
	}
	return u, signInSession(t, opts, u, authedAt)
}

// signInSession is another session of u's, authed at authedAt.
func signInSession(t *testing.T, opts server.Options, u *users.User, authedAt time.Time) string {
	t.Helper()
	sid, _ := ulid.New()
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID: u.ULID, CSRFToken: "csrf-settings", ExpiresAt: time.Now().Add(time.Hour), AuthedAt: authedAt,
	})
	return sid
}

func addPasskey(t *testing.T, opts server.Options, u *users.User, cred string) users.Identity {
	t.Helper()
	id := users.Identity{UserULID: u.ULID, Method: users.MethodPasskey, Provider: "gitstack.example", Subject: cred, Name: "MacBook"}
	if err := opts.Users.AddIdentity(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	return id
}

func removeForm(id users.Identity, devices bool) url.Values {
	f := url.Values{"method": {id.Method}, "provider": {id.Provider}, "subject": {id.Subject}}
	if devices {
		f.Set("devices", "1")
	}
	return f
}

// signInPost POSTs the removal form as an htmx request from session sid,
// returning the status, the HX-Redirect and the body.
func signInPost(t *testing.T, hs *httptest.Server, sid string, form url.Values) (int, string, string) {
	t.Helper()
	status, redirect, body, err := signInTry(hs, sid, form)
	if err != nil {
		t.Fatal(err)
	}
	return status, redirect, body
}

// signInTry is signInPost for a goroutine, which must not call t.Fatal.
func signInTry(hs *httptest.Server, sid string, form url.Values) (int, string, string, error) {
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/settings/sign-in/remove", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-settings")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := noRedirect.Do(req)
	if err != nil {
		return 0, "", "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("HX-Redirect"), string(body), err
}

func identityCount(t *testing.T, opts server.Options, u *users.User) int {
	t.Helper()
	ids, err := opts.Users.Identities(context.Background(), u.ULID)
	if err != nil {
		t.Fatal(err)
	}
	return len(ids)
}

// One method: its row with the account and dates, the Remove disabled
// beside "Only method", and the rail amber.
func TestSettingsSignIn_OneMethod(t *testing.T) {
	t.Parallel()
	base, opts, _ := signInServer(t)
	_, sid := signInUser(t, opts, "joel", 4100, time.Now())

	status, _, html := settingsGet(t, base, sid, "/settings")
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	doc := htmltest.Parse(t, html)
	row := `#sign-in [data-sign-in-row="github"]`
	doc.Assert(
		`#sign-in-title`,
		row+` [data-sign-in-only]`,
		row+` button[data-settings-confirm-open][disabled]`,
	)
	doc.AssertNone(row+` [data-sign-in-unavailable]`, `#sign-in [data-sign-in-error]`)
	if got := doc.One(row).Text(); !strings.Contains(got, "@joel-gh") || !strings.Contains(got, "never used") {
		t.Errorf("row text = %q; want the GitHub login and never used", got)
	}
	rail := doc.One(`#settings-rail-sign-in`)
	if !strings.Contains(rail.Text(), "GitHub only") || !rail.Has(`[data-tone="amber"]`) {
		t.Errorf("rail = %q; want GitHub only, amber", rail.HTML())
	}
}

// Two methods: both removable, the rail green. A method the server does
// not offer reads Unavailable and keeps nothing removable.
func TestSettingsSignIn_TwoMethodsAndUnavailable(t *testing.T) {
	t.Parallel()
	base, opts, _ := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4101, time.Now())
	addPasskey(t, opts, u, "cred-1")
	if err := opts.Users.AddIdentity(context.Background(), users.Identity{
		UserULID: u.ULID, Method: users.MethodOIDC, Provider: "https://id.example", Subject: "sub-1", Name: "joel@example.com",
	}); err != nil {
		t.Fatal(err)
	}

	_, _, html := settingsGet(t, base, sid, "/settings")
	doc := htmltest.Parse(t, html)
	for _, m := range []string{"github", "passkey"} {
		doc.Assert(`[data-sign-in-row="` + m + `"] button[data-settings-confirm-open]:not([disabled])`)
		doc.AssertNone(`[data-sign-in-row="` + m + `"] [data-sign-in-only]`)
	}
	oidc := `[data-sign-in-row="oidc"]`
	doc.Assert(oidc+` [data-sign-in-unavailable]`, oidc+` button[data-settings-confirm-open]:not([disabled])`)
	if !strings.Contains(doc.One(oidc).Text(), "Single sign-on") {
		t.Errorf("oidc row = %q; want its fallback label", doc.One(oidc).Text())
	}
	rail := doc.One(`#settings-rail-sign-in`)
	if !strings.Contains(rail.Text(), "2 methods") || !rail.Has(`[data-tone="green"]`) {
		t.Errorf("rail = %q; want 2 methods, green", rail.HTML())
	}
}

// A removal with no recent sign-in goes to re-authenticate, back to the
// page with the row's confirm open, and removes nothing.
func TestSettingsSignIn_RemoveNeedsRecentAuth(t *testing.T) {
	t.Parallel()
	base, opts, audit := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4102, time.Now().Add(-sessions.RecentAuth-time.Minute))
	pk := addPasskey(t, opts, u, "cred-2")

	status, redirect, _ := signInPost(t, base, sid, removeForm(pk, false))
	if status != http.StatusNoContent || !strings.HasPrefix(redirect, "/login/reauth?next=") {
		t.Fatalf("stale removal = %d, HX-Redirect %q; want the re-authentication page", status, redirect)
	}
	next, _ := url.ParseQuery(strings.TrimPrefix(redirect, "/login/reauth?"))
	back := next.Get("next")
	if !strings.HasPrefix(back, "/settings?remove=") || !strings.HasSuffix(back, "#sign-in") {
		t.Fatalf("next = %q; want the settings page with the row's confirm", back)
	}
	if identityCount(t, opts, u) != 2 || len(audit.rows) != 0 {
		t.Fatal("a stale removal removed or audited something")
	}

	// Back from re-authenticating, the row's confirm is open.
	_, _, html := settingsGet(t, base, sid, back)
	doc := htmltest.Parse(t, html)
	doc.Assert(`[data-sign-in-row="passkey"] [data-settings-confirm]:not([hidden])`, `[data-sign-in-row="passkey"] [data-settings-confirm-base][hidden]`)
	doc.Assert(`[data-sign-in-row="github"] [data-settings-confirm][hidden]`)
	doc.AssertNone(`[data-sign-in-row="passkey"] input[name="devices"][checked]`)
	doc.Assert(`[data-sign-in-row="passkey"] [data-settings-confirm-error][hidden]`)

	// A ticked "Sign out every device and token" box comes back ticked.
	_, redirect, _ = signInPost(t, base, sid, removeForm(pk, true))
	next, _ = url.ParseQuery(strings.TrimPrefix(redirect, "/login/reauth?"))
	back = next.Get("next")
	if !strings.Contains(back, "&devices=1#sign-in") {
		t.Fatalf("next = %q; want the ticked box carried", back)
	}
	_, _, html = settingsGet(t, base, sid, back)
	doc = htmltest.Parse(t, html)
	doc.Assert(`[data-sign-in-row="passkey"] [data-settings-confirm]:not([hidden]) input[name="devices"][checked]`)
	doc.AssertNone(`[data-sign-in-row="github"] input[name="devices"][checked]`)
}

// A removal after a recent sign-in: the identity goes, every other session
// is signed out and this one kept, devices stay unless the box is ticked,
// and it is audited.
func TestSettingsSignIn_RemoveRevokes(t *testing.T) {
	t.Parallel()
	base, opts, audit := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4103, time.Now())
	other := signInSession(t, opts, u, time.Now())
	pk := addPasskey(t, opts, u, "cred-3")
	pk2 := addPasskey(t, opts, u, "cred-4")
	dev := settingsDevice(t, opts, u.ULID, "joel-mbp", ago(time.Hour), ago(time.Minute))
	_, bystander := signInUser(t, opts, "ana", 4104, time.Now())

	status, _, body := signInPost(t, base, sid, removeForm(pk, false))
	if status != http.StatusOK {
		t.Fatalf("status %d; body %s", status, body)
	}
	if identityCount(t, opts, u) != 2 {
		t.Fatal("the passkey survived")
	}
	if _, ok := opts.Sessions.Get(context.Background(), other); ok {
		t.Error("another session survived the removal")
	}
	if _, ok := opts.Sessions.Get(context.Background(), sid); !ok {
		t.Error("the removing session was signed out")
	}
	if _, ok := opts.Sessions.Get(context.Background(), bystander); !ok {
		t.Error("another user's session was signed out")
	}
	if _, ok := opts.Devices.ByULID(context.Background(), dev); !ok {
		t.Error("a device was revoked without the box")
	}
	doc := htmltest.Parse(t, body)
	doc.Assert(`#sign-in`, `#settings-rail-sign-in[hx-swap-oob="true"]`)
	doc.AssertNone(`[data-sign-in-error]`)
	if want := u.ULID + " auth.method_remove user:" + u.ULID; len(audit.rows) != 1 || audit.rows[0] != want {
		t.Fatalf("audit = %v; want %q", audit.rows, want)
	}
	if a := audit.args[0]; a["method"] != "passkey" || a["subject"] != "cred-3" || a["devices_revoked"] != 0 || a["sessions_revoked"] != true {
		t.Errorf("audit args = %v", a)
	}

	// With the box ticked the devices go too.
	signInPost(t, base, sid, removeForm(pk2, true))
	if _, ok := opts.Devices.ByULID(context.Background(), dev); ok {
		t.Error("the device survived a removal with the box ticked")
	}
	if a := audit.args[len(audit.args)-1]; a["devices_revoked"] != 1 {
		t.Errorf("audit args = %v; want one device revoked", a)
	}
}

// With the box ticked a removal revokes the user's scoped tokens with
// their devices, and the audit row counts them; unticked, they stay.
func TestSettingsSignIn_RemoveRevokesScopedTokens(t *testing.T) {
	t.Parallel()
	audit := &signInAudit{}
	set := methods.NewSet(pageMethod{"github", "GitHub"}, pageMethod{"passkey", "Passkey"})
	var tokens *scopedtokens.Store
	_, base, opts := testutil.NewTestServerWithDB(t, func(o *server.Options, sqlDB *sql.DB) {
		o.SignInMethods = func() methods.Set { return set }
		o.Audit = audit.record
		tokens = scopedtokens.NewStore(sqlDB, sqlDB)
		o.RevokeScopedTokens = tokens.DeleteByUser
	})
	u, sid := signInUser(t, opts, "joel", 4120, time.Now())
	pk := addPasskey(t, opts, u, "cred-5")
	pk2 := addPasskey(t, opts, u, "cred-6")
	ctx := context.Background()
	if err := opts.Repos.Create(ctx, registry.Repo{
		ID: repotest.ID("joel", "site"), Namespace: "joel", Name: "site", OwnerULID: u.ULID,
		CreatedAt: "2026-06-10T00:00:00Z", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := tokens.Create(ctx, u.ULID, repotest.ID("joel", "site"), "ci", scopedtokens.Spec{}, time.Now().Add(24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	left := func() int {
		t.Helper()
		toks, err := tokens.ByUser(ctx, u.ULID)
		if err != nil {
			t.Fatal(err)
		}
		return len(toks)
	}

	signInPost(t, base, sid, removeForm(pk, false))
	if n := left(); n != 2 {
		t.Errorf("%d scoped tokens left after a removal without the box; want 2", n)
	}
	signInPost(t, base, sid, removeForm(pk2, true))
	if n := left(); n != 0 {
		t.Errorf("%d scoped tokens left after a removal with the box ticked; want none", n)
	}
	if a := audit.args[len(audit.args)-1]; a["scoped_tokens_revoked"] != int64(2) || a["scoped_tokens_failed"] != nil {
		t.Errorf("audit args = %v; want two scoped tokens revoked", a)
	}
}

// The last working method is refused, even with a method that does not
// work beside it, and another user's identity is not the viewer's to
// remove.
func TestSettingsSignIn_RemoveGuard(t *testing.T) {
	t.Parallel()
	base, opts, audit := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4105, time.Now())
	other := signInSession(t, opts, u, time.Now())
	if err := opts.Users.AddIdentity(context.Background(), users.Identity{
		UserULID: u.ULID, Method: users.MethodOIDC, Provider: "https://id.example", Subject: "sub-2",
	}); err != nil {
		t.Fatal(err)
	}
	ana, _ := signInUser(t, opts, "ana", 4106, time.Now())
	anaPK := addPasskey(t, opts, ana, "cred-ana")

	status, _, body := signInPost(t, base, sid, removeForm(users.GitHubIdentity(4105, ""), false))
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if identityCount(t, opts, u) != 2 {
		t.Fatal("the last working method was removed")
	}
	htmltest.Parse(t, body).AssertText(`[data-sign-in-error]`, "Add another sign-in method before removing this one.")
	if _, ok := opts.Sessions.Get(context.Background(), other); !ok {
		t.Error("a refused removal signed other sessions out")
	}

	signInPost(t, base, sid, removeForm(anaPK, false))
	if identityCount(t, opts, ana) != 2 {
		t.Error("removed another user's identity")
	}
	if len(audit.rows) != 0 {
		t.Errorf("audit = %v; want none", audit.rows)
	}

	// Without JavaScript the refusal rides the redirect.
	req, _ := http.NewRequest(http.MethodPost, base.URL+"/settings/sign-in/remove", strings.NewReader(removeForm(users.GitHubIdentity(4105, ""), false).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc := res.Header.Get("Location"); loc != "/settings?sign_in_err=last_sign_in_method#sign-in" {
		t.Errorf("Location = %q", loc)
	}
}

// Two removals at once, of the viewer's two working methods, from two
// tabs: each page showed the other method still there, so the store's
// transaction decides, and exactly one goes.
func TestSettingsSignIn_RemoveRace(t *testing.T) {
	t.Parallel()
	base, opts, _ := signInServer(t)
	for i := range 5 {
		ghID := int64(4200 + i)
		u, sid := signInUser(t, opts, fmt.Sprintf("racer%d", i), ghID, time.Now())
		pk := addPasskey(t, opts, u, fmt.Sprintf("race-%d", i))
		var bodies [2]string
		var errs [2]error
		dbtest.Together(
			func() {
				_, _, bodies[0], errs[0] = signInTry(base, sid, removeForm(users.GitHubIdentity(ghID, ""), false))
			},
			func() { _, _, bodies[1], errs[1] = signInTry(base, sid, removeForm(pk, false)) },
		)
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if n := identityCount(t, opts, u); n != 1 {
			t.Fatalf("round %d: %d identities left; want 1", i, n)
		}
		refused := 0
		for _, b := range bodies {
			if strings.Contains(b, "Add another sign-in method") {
				refused++
			}
		}
		if refused != 1 {
			t.Fatalf("round %d: %d refusals; want 1", i, refused)
		}
	}
}

// A viewer with no GitHub sign-in is offered one: a plain POST to
// /auth/github/link carrying the session's token. One who has it is not.
// A refused link's code shows as the section's callout.
func TestSettingsSignIn_AddGitHub(t *testing.T) {
	t.Parallel()
	base, opts, _ := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4300, time.Now())
	_, _, html := settingsGet(t, base, sid, "/settings")
	htmltest.Parse(t, html).AssertNone(`[data-add-sign-in="github"]`)

	addPasskey(t, opts, u, "cred-add")
	if err := opts.Users.RemoveIdentity(context.Background(), u.ULID, users.MethodGitHub, "", "4300", nil); err != nil {
		t.Fatal(err)
	}
	_, _, html = settingsGet(t, base, sid, "/settings?sign_in_err=github_account_mismatch")
	doc := htmltest.Parse(t, html)
	form := `#sign-in form[method="post"][action="/auth/github/link"][hx-boost="false"]`
	doc.Assert(form+` input[name="csrf"][value="csrf-settings"]`, form+` button[data-add-sign-in="github"]`)
	doc.AssertText(`[data-sign-in-error]`, "GitHub signed in as a different account from @joel-gh. Sign in to GitHub as @joel-gh, then add it again.")

	// A signup's GitHub account offered to an account that has another
	// (/signup/link).
	_, _, html = settingsGet(t, base, sid, "/settings?sign_in_err=github_account_other")
	htmltest.Parse(t, html).AssertText(`[data-sign-in-error]`, "This account already has a GitHub account, @joel-gh.")
}
