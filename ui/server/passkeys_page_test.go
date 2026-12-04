package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The re-authentication page's passkey form: a plain POST to /auth/reauth
// with an empty credential field passkeys.js fills, its button the primary
// one when it is listed first, and the script.
func TestReauthPagePasskeyForm(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReauthMethods = func(context.Context, *users.User) ([]methods.Method, error) {
			return []methods.Method{pageMethod{"passkey", "Passkey"}, pageMethod{"github", "GitHub"}}, nil
		}
	})
	_, cookie := seedFeedbackUserWithHandle(t, opts, "joel", false)
	_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings", cookie)
	doc := htmltest.Parse(t, html)
	form := `form[method="post"][action="/auth/reauth"][data-passkey-scope]`
	doc.Assert(
		form+` input[name="method"][value="passkey"]`,
		form+` input[name="credential"][value=""]`,
		form+` button[data-passkey-reauth].gs-btn-secondary`,
		form+` [data-passkey-status]`,
		`button[data-reauth-method="github"].gs-btn-secondary`,
		`script[src="`+ui.AssetURL("passkeys.js")+`"]`,
	)
	for code, want := range map[string]string{
		methods.CodePasskeyFailed: "Passkey sign-in failed. Try again.",
		methods.CodePasskeyLocked: "That passkey is locked because it may have been copied. Use another method, then remove it in Settings.",
	} {
		_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings&err="+code, cookie)
		htmltest.Parse(t, html).AssertText(`[data-reauth-error="`+code+`"]`, want)
	}
}

// The login page offers passkey sign-in when the server has passkeys.
func TestLoginPagePasskeyButton(t *testing.T) {
	t.Parallel()
	set := methods.NewSet(pageMethod{"passkey", "Passkey"})
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
		o.GitHubOAuthEnabled = true
	})
	res, err := http.Get(hs.URL + "/login?next=%2Fsettings")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	doc := htmltest.Parse(t, string(body))
	doc.Assert(
		`a.gs-btn-secondary[href^="/auth/github/start"]`,
		`[data-passkey-scope] button[data-passkey-signin][data-next="/settings"].gs-btn-secondary`,
		`[data-passkey-scope] [data-passkey-status]`,
		`script[src="`+ui.AssetURL("passkeys.js")+`"]`,
	)

	// Without passkeys the button and its script are absent.
	_, bare, _ := testutil.NewTestServerWithOptions(t, func(o *server.Options) { o.GitHubOAuthEnabled = true })
	res, err = http.Get(bare.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ = io.ReadAll(res.Body)
	htmltest.Parse(t, string(body)).AssertNone(`[data-passkey-signin]`, `script[src="`+ui.AssetURL("passkeys.js")+`"]`)
}

// lockedCredential is a stored passkey a clone warning locked.
func lockedCredential(t *testing.T) string {
	t.Helper()
	enc, err := passkeys.Encode(webauthn.Credential{ID: []byte{1, 2, 3}, PublicKey: []byte{4, 5, 6},
		Authenticator: webauthn.Authenticator{CloneWarning: true}})
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

// Settings with passkeys: Add passkey (its name prefilled after a
// re-authentication), Rename on passkey rows only, and a locked passkey's
// tag.
func TestSettingsSignIn_Passkeys(t *testing.T) {
	t.Parallel()
	base, opts, _ := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4400, time.Now())
	addPasskey(t, opts, u, "cred-laptop")
	locked := users.Identity{UserULID: u.ULID, Method: users.MethodPasskey, Provider: "gitstack.example",
		Subject: passkeys.Subject([]byte{1, 2, 3}), Name: "Old key", Credential: lockedCredential(t)}
	if err := opts.Users.AddIdentity(context.Background(), locked); err != nil {
		t.Fatal(err)
	}

	_, _, html := settingsGet(t, base, sid, "/settings?passkey_name=Work+phone")
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`#sign-in form[data-passkey-add][data-passkey-scope] input[name="name"][value="Work phone"][maxlength="64"]`,
		`#sign-in form[data-passkey-add] button[type="submit"][data-add-sign-in="passkey"]`,
		`#sign-in form[data-passkey-add] [data-passkey-status]`,
		`script[src="`+ui.AssetURL("passkeys.js")+`"]`,
	)
	doc.Assert(`[data-sign-in-row="passkey"] button[data-passkey-rename-open]`,
		`[data-sign-in-row="passkey"] form[data-passkey-rename][hidden][hx-post="/settings/sign-in/rename"] input[name="name"][value="MacBook"]`)
	doc.AssertNone(`[data-sign-in-row="github"] [data-passkey-rename-open]`)
	if got := doc.Count(`[data-sign-in-locked]`); got != 1 {
		t.Errorf("%d locked tags; want 1 (the old key)", got)
	}
	doc.AssertText(`[data-sign-in-locked]`, "Locked")

	// A name that would be refused is not prefilled.
	_, _, html = settingsGet(t, base, sid, "/settings?passkey_name="+url.QueryEscape(strings.Repeat("x", 65)))
	htmltest.Parse(t, html).Assert(`form[data-passkey-add] input[name="name"][value=""]`)
}

// renamePost is POST /settings/sign-in/rename through htmx.
func renamePost(t *testing.T, base, sid string, form url.Values) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/settings/sign-in/rename", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-settings")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("rename = %d %s", res.StatusCode, body)
	}
	return string(body)
}

// Renaming a passkey: the section comes back with the cleaned name; a long
// name, a GitHub row and another user's passkey are refused or left alone.
// A rename needs no recent sign-in.
func TestSettingsSignIn_RenamePasskey(t *testing.T) {
	t.Parallel()
	base, opts, _ := signInServer(t)
	u, sid := signInUser(t, opts, "joel", 4500, time.Now().Add(-time.Hour))
	pk := addPasskey(t, opts, u, "cred-rename")

	form := func(id users.Identity, name string) url.Values {
		return url.Values{"method": {id.Method}, "provider": {id.Provider}, "subject": {id.Subject}, "name": {name}}
	}
	body := renamePost(t, base.URL, sid, form(pk, "  Work   laptop "))
	htmltest.Parse(t, body).AssertText(`[data-sign-in-row="passkey"] [data-sign-in-name]`, "Work laptop")

	body = renamePost(t, base.URL, sid, form(pk, strings.Repeat("x", 65)))
	htmltest.Parse(t, body).AssertText(`[data-sign-in-error]`, "Use a name of up to 64 characters.")

	body = renamePost(t, base.URL, sid, form(users.GitHubIdentity(4500, ""), "mine"))
	htmltest.Parse(t, body).AssertText(`[data-sign-in-error]`, "Couldn't rename that passkey. Try again.")

	other, _ := signInUser(t, opts, "kim", 4501, time.Now())
	theirs := addPasskey(t, opts, other, "cred-theirs")
	renamePost(t, base.URL, sid, form(theirs, "stolen"))
	ids, _ := opts.Users.Identities(context.Background(), other.ULID)
	for _, id := range ids {
		if id.Method == users.MethodPasskey && id.Name != "MacBook" {
			t.Errorf("kim's passkey was renamed to %q", id.Name)
		}
	}
}
