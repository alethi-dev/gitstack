package server_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// codesServer is signInServer with a recovery code store over its
// database.
func codesServer(t *testing.T) (*httptest.Server, server.Options, *recoverycodes.Store, *signInAudit) {
	t.Helper()
	audit := &signInAudit{}
	set := methods.NewSet(pageMethod{"github", "GitHub"}, pageMethod{"passkey", "Passkey"})
	var store *recoverycodes.Store
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *server.Options, sqlDB *sql.DB) {
		store = recoverycodes.NewStore(sqlDB)
		o.SignInMethods = func() methods.Set { return set }
		o.RecoveryCodes = store
		o.Audit = audit.record
	})
	return hs, opts, store, audit
}

// codesPost is an htmx POST of form to path from session sid, as the page
// sends it, returning the status and the HX-Redirect.
func codesPost(t *testing.T, hs *httptest.Server, sid, path string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, hs.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-settings")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("HX-Redirect")
}

// storeSet generates a set and stores it as u's.
func storeSet(t *testing.T, store *recoverycodes.Store, u *users.User) []string {
	t.Helper()
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(context.Background(), u.ULID, codes); err != nil {
		t.Fatal(err)
	}
	return codes
}

// The sign-in page links to the code page, which asks for a handle and a
// code, shows a refusal with the handle kept, and sends a signed-in
// browser on.
func TestRecoveryCodePage(t *testing.T) {
	t.Parallel()
	hs, opts, _, _ := codesServer(t)

	_, _, html := settingsGet(t, hs, "", "/login")
	htmltest.Parse(t, html).Assert(`a[href="/login/recovery-code"][data-login-recovery-code]`)

	status, _, html := settingsGet(t, hs, "", "/login/recovery-code")
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`form[method="post"][action="/auth/recovery-code"][data-recovery-code-form] input[name="handle"][required]`,
		`form[data-recovery-code-form] input[name="code"][autocomplete="one-time-code"][required]`,
		`form[data-recovery-code-form] button[type="submit"][data-recovery-code-continue]`,
	)
	doc.AssertNone(`[data-recovery-code-error]`)

	for code, want := range map[string]string{
		"code_invalid":     "That handle and code don't match an unused recovery code.",
		"rate_limited":     "Too many tries. Wait a few minutes, then try again.",
		"account_disabled": "This account is disabled.",
	} {
		_, _, html := settingsGet(t, hs, "", "/login/recovery-code?err="+code+"&handle=ana")
		doc := htmltest.Parse(t, html)
		doc.AssertText(`[data-recovery-code-error="`+code+`"]`, want)
		if got := doc.One(`input[name="handle"]`).Attr("value"); got != "ana" {
			t.Errorf("%s: handle = %q, want ana", code, got)
		}
	}

	_, sid := signInUser(t, opts, "joel", 4200, time.Now())
	if status, loc, _ := settingsGet(t, hs, sid, "/login/recovery-code"); status != http.StatusFound || loc != "/joel" {
		t.Errorf("signed in: %d to %q; want 302 to /joel", status, loc)
	}
}

// Generate needs a recent sign-in and shows a new set; only Continue with
// "I saved these codes" ticked stores it, replacing the old set, which
// works until then.
func TestRecoveryCodesGenerate(t *testing.T) {
	t.Parallel()
	hs, opts, store, audit := codesServer(t)
	ctx := context.Background()
	u, stale := signInUser(t, opts, "joel", 4300, time.Now().Add(-time.Hour))

	// A stale session re-authenticates first, at the page and at Generate.
	if status, loc, _ := settingsGet(t, hs, stale, "/settings/recovery-codes"); status != http.StatusFound ||
		loc != "/login/reauth?next=%2Fsettings%2Frecovery-codes" {
		t.Fatalf("stale page: %d to %q", status, loc)
	}
	if _, redirect := codesPost(t, hs, stale, "/settings/recovery-codes", nil); redirect != "/login/reauth?next=%2Fsettings%2Frecovery-codes" {
		t.Fatalf("stale generate: HX-Redirect %q", redirect)
	}
	if _, held, _ := store.Held(context.Background(), stale); held {
		t.Fatal("a stale session got a set")
	}

	sid := signInSession(t, opts, u, time.Now())
	_, _, html := settingsGet(t, hs, sid, "/settings/recovery-codes")
	doc := htmltest.Parse(t, html)
	doc.AssertText(`[data-recovery-codes-status]`, "You have no recovery codes.")
	doc.Assert(`form[hx-post="/settings/recovery-codes"] [data-recovery-codes-make]`)
	doc.AssertNone(`[data-recovery-codes-replace]`, `[data-recovery-code]`)

	old := storeSet(t, store, u)
	_, _, html = settingsGet(t, hs, sid, "/settings/recovery-codes")
	doc = htmltest.Parse(t, html)
	if got := doc.One(`[data-recovery-codes-status]`).Text(); !strings.HasPrefix(strings.TrimSpace(got), "10 of 10 left, made ") {
		t.Errorf("status = %q", got)
	}
	doc.Assert(`[data-recovery-codes-replace]`)

	if status, redirect := codesPost(t, hs, sid, "/settings/recovery-codes", nil); status != http.StatusNoContent || redirect != "/settings/recovery-codes" {
		t.Fatalf("generate: %d, HX-Redirect %q", status, redirect)
	}
	// Nothing is stored yet: the old set still works.
	if ok, err := store.Valid(ctx, u.ULID, old[0]); err != nil || !ok {
		t.Fatalf("old code after generate = %v, %v; want it still valid", ok, err)
	}
	// The page shows the new set, again on a reload, with Continue
	// behind the box and a line that the old codes still work.
	var shown []string
	for range 2 {
		_, _, html = settingsGet(t, hs, sid, "/settings/recovery-codes")
		doc = htmltest.Parse(t, html)
		shown = nil
		for _, n := range doc.All(`[data-recovery-codes] [data-recovery-code]`) {
			shown = append(shown, n.Text())
		}
		if len(shown) != recoverycodes.SetSize {
			t.Fatalf("shown %d codes, want %d", len(shown), recoverycodes.SetSize)
		}
		doc.Assert(
			`[data-recovery-codes][data-recovery-codes-file="gitstack-recovery-codes-joel.txt"]`,
			`.ph-no-capture[data-recovery-codes]`, `button.ph-no-capture[data-copy-text]`, `button[data-recovery-codes-download]`,
			`form[hx-post="/settings/recovery-codes/done"] input[type="checkbox"][name="saved"][required]`,
			`button[data-recovery-codes-continue][disabled]`,
		)
		doc.AssertText(`[data-recovery-codes-old-works]`, "Your current codes keep working until you continue.")
	}
	if ok, _ := store.Valid(ctx, u.ULID, shown[0]); ok {
		t.Fatal("a shown code works before Continue")
	}

	// Continue without the box goes back and stores nothing; with it the
	// new set replaces the old one.
	if _, redirect := codesPost(t, hs, sid, "/settings/recovery-codes/done", nil); redirect != "/settings/recovery-codes" {
		t.Fatalf("done unticked: HX-Redirect %q", redirect)
	}
	if ok, _ := store.Valid(ctx, u.ULID, old[0]); !ok {
		t.Fatal("an unticked Continue replaced the set")
	}
	if _, redirect := codesPost(t, hs, sid, "/settings/recovery-codes/done", url.Values{"saved": {"1"}}); redirect != "/settings#sign-in" {
		t.Fatalf("done: HX-Redirect %q", redirect)
	}
	if ok, _ := store.Valid(ctx, u.ULID, old[0]); ok {
		t.Fatal("an old code works after Continue")
	}
	if ok, _ := store.Valid(ctx, u.ULID, shown[0]); !ok {
		t.Fatal("a shown code does not work after Continue")
	}
	_, _, html = settingsGet(t, hs, sid, "/settings/recovery-codes")
	htmltest.Parse(t, html).AssertNone(`[data-recovery-code]`)
	// A second Continue has nothing to store.
	if _, redirect := codesPost(t, hs, sid, "/settings/recovery-codes/done", url.Values{"saved": {"1"}}); redirect != "/settings/recovery-codes?err=expired" {
		t.Fatalf("second done: HX-Redirect %q", redirect)
	}
	_, _, html = settingsGet(t, hs, sid, "/settings/recovery-codes?err=expired")
	htmltest.Parse(t, html).AssertText(`[data-recovery-codes-error]`, "Those codes expired before you saved them. Generate a new set.")

	rows := strings.Join(audit.rows, "\n")
	if strings.Count(rows, u.ULID+" auth.recovery_codes_made user:"+u.ULID) != 1 {
		t.Errorf("audit = %v, want one auth.recovery_codes_made", audit.rows)
	}
}

// After a passkey signup the page shows the set held for the new session.
// Continue stores it and goes on to where the signup was headed; skipping
// the page stores nothing, so Settings warns.
func TestRecoveryCodesAfterSignup(t *testing.T) {
	t.Parallel()
	hs, opts, store, _ := codesServer(t)
	ctx := context.Background()
	u, err := opts.Users.Create(ctx, users.NewUser{ULID: "01HZSSSSSSSSSSSSSSSSSSSSSS", Handle: "ana", Identity: users.Identity{
		Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-ana", Name: "Phone",
	}})
	if err != nil {
		t.Fatal(err)
	}
	sid := signInSession(t, opts, u, time.Now())
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatal(err)
	}
	store.Hold(context.Background(), sid, recoverycodes.Held{UserULID: u.ULID, Codes: codes, Signup: true})
	_, _, html := settingsGet(t, hs, sid, "/settings/recovery-codes?next=%2Fana")
	doc := htmltest.Parse(t, html)
	if got := doc.All(`[data-recovery-code]`)[0].Text(); got != codes[0] {
		t.Fatalf("first code = %q, want %q", got, codes[0])
	}
	doc.Assert(`form[hx-post="/settings/recovery-codes/done"] input[type="hidden"][name="next"][value="/ana"]`)
	doc.AssertNone(`[data-recovery-codes-old-works]`)
	// Another browser of the account sees no codes.
	other := signInSession(t, opts, u, time.Now())
	_, _, html = settingsGet(t, hs, other, "/settings/recovery-codes")
	htmltest.Parse(t, html).AssertNone(`[data-recovery-code]`)

	// Skipped: no set, and the passkey-only warning shows.
	_, _, html = settingsGet(t, hs, other, "/settings")
	htmltest.Parse(t, html).AssertText(`[data-recovery-codes-note="amber"]`, "Without codes, losing your passkeys locks you out.")
	if st, _ := store.Status(ctx, u.ULID); st.HasSet() {
		t.Fatal("a held set counts as stored")
	}

	if _, redirect := codesPost(t, hs, sid, "/settings/recovery-codes/done", url.Values{"saved": {"1"}, "next": {"/ana"}}); redirect != "/login/continue?next=%2Fana" {
		t.Fatalf("done: HX-Redirect %q", redirect)
	}
	if _, held, _ := store.Held(context.Background(), sid); held {
		t.Fatal("codes still held after Continue")
	}
	if ok, _ := store.Valid(ctx, u.ULID, codes[0]); !ok {
		t.Fatal("the signup set was not stored")
	}
}

// A held set is its owner's: another account's session that somehow holds
// the key cannot store it.
func TestRecoveryCodesHeldForAnother(t *testing.T) {
	t.Parallel()
	hs, opts, store, _ := codesServer(t)
	ana, sid := signInUser(t, opts, "ana", 4600, time.Now())
	ben, _ := signInUser(t, opts, "ben", 4700, time.Now())
	codes, _ := recoverycodes.Generate()
	store.Hold(context.Background(), sid, recoverycodes.Held{UserULID: ben.ULID, Codes: codes})
	_, _, html := settingsGet(t, hs, sid, "/settings/recovery-codes")
	htmltest.Parse(t, html).AssertNone(`[data-recovery-code]`)
	if _, redirect := codesPost(t, hs, sid, "/settings/recovery-codes/done", url.Values{"saved": {"1"}}); redirect != "/settings/recovery-codes?err=expired" {
		t.Fatalf("done: HX-Redirect %q", redirect)
	}
	for _, u := range []*users.User{ana, ben} {
		if st, _ := store.Status(context.Background(), u.ULID); st.HasSet() {
			t.Fatalf("%s has a set", u.Handle)
		}
	}
}

// The Settings row: the count and date, and the warning or reminder the
// account's state calls for.
func TestSettingsRecoveryCodesRow(t *testing.T) {
	t.Parallel()
	hs, opts, store, _ := codesServer(t)
	ctx := context.Background()

	// GitHub only, no codes: a gray reminder.
	gh, ghSid := signInUser(t, opts, "gh", 4500, time.Now())
	_, _, html := settingsGet(t, hs, ghSid, "/settings")
	doc := htmltest.Parse(t, html)
	doc.AssertText(`#sign-in [data-recovery-codes-row] [data-recovery-codes-summary]`, "None yet")
	doc.AssertText(`[data-recovery-codes-note="gray"]`, "Codes get you back in if you lose your only sign-in method.")
	doc.AssertText(`a[href="/settings/recovery-codes"][data-recovery-codes-open]`, "Generate")

	// A second method and a full set: no note, Regenerate.
	addPasskey(t, opts, gh, "cred-gh")
	storeSet(t, store, gh)
	_, _, html = settingsGet(t, hs, ghSid, "/settings")
	doc = htmltest.Parse(t, html)
	doc.AssertNone(`[data-recovery-codes-note]`)
	if got := doc.One(`[data-recovery-codes-summary]`).Text(); !strings.Contains(got, "10 of 10 left") || !strings.Contains(got, "made ") {
		t.Errorf("summary = %q", got)
	}
	doc.AssertText(`[data-recovery-codes-open]`, "Regenerate")

	// Passkey only, no codes: amber.
	pk, err := opts.Users.Create(ctx, users.NewUser{ULID: "01HZPPPPPPPPPPPPPPPPPPPPPP", Handle: "pk", Identity: users.Identity{
		Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-pk", Name: "Phone",
	}})
	if err != nil {
		t.Fatal(err)
	}
	pkSid := signInSession(t, opts, pk, time.Now())
	_, _, html = settingsGet(t, hs, pkSid, "/settings")
	htmltest.Parse(t, html).AssertText(`[data-recovery-codes-note="amber"]`, "Without codes, losing your passkeys locks you out.")

	// Two or fewer left: amber.
	codes := storeSet(t, store, pk)
	for _, c := range codes[:8] {
		if _, err := store.Use(ctx, pk.ULID, c); err != nil {
			t.Fatal(err)
		}
	}
	_, _, html = settingsGet(t, hs, pkSid, "/settings")
	doc = htmltest.Parse(t, html)
	doc.AssertText(`[data-recovery-codes-note="amber"]`, "Running low. Generate a new set.")
	if got := doc.One(`[data-recovery-codes-summary]`).Text(); !strings.Contains(got, "2 of 10 left") {
		t.Errorf("summary = %q", got)
	}
	for _, c := range codes[8:] {
		if _, err := store.Use(ctx, pk.ULID, c); err != nil {
			t.Fatal(err)
		}
	}
	_, _, html = settingsGet(t, hs, pkSid, "/settings")
	htmltest.Parse(t, html).AssertText(`[data-recovery-codes-note="amber"]`, "Every code is used. Generate a new set.")

	// Codes are no sign-in method: the one passkey is still the only
	// method, and the store refuses to remove it.
	htmltest.Parse(t, html).Assert(`[data-sign-in-row="passkey"] [data-sign-in-only]`)
	set := opts.SignInMethods()
	if err := opts.Users.RemoveIdentity(ctx, pk.ULID, users.MethodPasskey, "gitstack.example", "cred-pk", set.Works); !errors.Is(err, users.ErrLastSignInMethod) {
		t.Fatalf("remove the only passkey with codes on file: err = %v, want ErrLastSignInMethod", err)
	}
}
