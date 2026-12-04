package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// oidcPageMethod is the OIDC provider as the pages see it: an identity
// works only at its issuer.
type oidcPageMethod struct{ pageMethod }

func (oidcPageMethod) Works(id users.Identity) bool {
	return id.Method == users.MethodOIDC && id.Provider == "https://sso.example"
}

func loginGet(t *testing.T, base, query string) string {
	t.Helper()
	res, err := http.Get(base + "/login?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/login = %d", res.StatusCode)
	}
	return string(body)
}

// The login page offers the provider by name, primary when GitHub is not
// offered, and names it in its refusals.
func TestLoginPageOffersTheOIDCProvider(t *testing.T) {
	t.Parallel()
	sso := oidcPageMethod{pageMethod{"oidc", "Acme SSO"}}
	_, hs, _ := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return methods.NewSet(sso) }
	})
	doc := htmltest.Parse(t, loginGet(t, hs.URL, "next=%2Fana"))
	link := `a[data-oidc-signin][href="/auth/oidc/start?next=%2Fana"][hx-boost="false"]`
	doc.Assert(link + `.gs-btn-secondary svg`)
	doc.AssertText(link, "Sign in with Acme SSO")

	for code, want := range map[string]string{
		"oidc_unavailable":   "Acme SSO can't be reached right now. Try again in a minute.",
		"oidc_state_invalid": "That sign-in expired or began in another browser. Try again.",
		"oidc_token_invalid": "Acme SSO sign-in failed. Try again.",
		"identity_taken":     "That Acme SSO account is a sign-in method for another GitStack account.",
		"cancelled":          "Sign-in was cancelled.",
	} {
		htmltest.Parse(t, loginGet(t, hs.URL, "err="+code)).AssertText(`[role="alert"]`, want)
	}
}

// Settings: an identity at the provider reads as it, and Add <provider>
// shows only to an account with none at its issuer; one at another issuer
// does not count.
func TestSettingsSignIn_AddOIDC(t *testing.T) {
	t.Parallel()
	audit := &signInAudit{}
	set := methods.NewSet(pageMethod{"github", "GitHub"}, oidcPageMethod{pageMethod{"oidc", "Acme SSO"}})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
		o.Audit = audit.record
	})
	u, sid := signInUser(t, opts, "joel", 4400, time.Now())
	_, _, html := settingsGet(t, hs, sid, "/settings")
	doc := htmltest.Parse(t, html)
	form := `#sign-in form[method="post"][action="/auth/oidc/link"][hx-boost="false"]`
	doc.Assert(form+` input[name="csrf"][value="csrf-settings"]`, form+` svg`, form+` button[data-add-sign-in="oidc"][aria-label="Add Acme SSO"]`)
	doc.AssertText(form+` button`, "Add")
	if !strings.Contains(doc.One(form).Text(), "Acme SSO") {
		t.Errorf("the Add row does not name the provider: %q", doc.One(form).Text())
	}

	// One at another issuer does not hide Add.
	if err := opts.Users.AddIdentity(context.Background(), users.Identity{UserULID: u.ULID, Method: users.MethodOIDC, Provider: "https://old-sso.example", Subject: "s-old", Name: "joel@old"}); err != nil {
		t.Fatal(err)
	}
	_, _, html = settingsGet(t, hs, sid, "/settings")
	htmltest.Parse(t, html).Assert(`[data-add-sign-in="oidc"]`)

	if err := opts.Users.AddIdentity(context.Background(), users.Identity{UserULID: u.ULID, Method: users.MethodOIDC, Provider: "https://sso.example", Subject: "s-1", Name: "joel@acme"}); err != nil {
		t.Fatal(err)
	}
	_, _, html = settingsGet(t, hs, sid, "/settings?sign_in_err=oidc_cancelled")
	doc = htmltest.Parse(t, html)
	doc.AssertNone(`[data-add-sign-in="oidc"]`)
	row := `[data-sign-in-row="oidc"]:has([data-sign-in-name])`
	doc.Assert(row + ` svg`)
	doc.AssertText(`[data-sign-in-error]`, "Acme SSO sign-in was cancelled.")
}

// An identity at an issuer the server has left reads as unavailable "for"
// that issuer, under the generic label, and can go while another method
// works.
func TestSettingsSignIn_StaleIssuer(t *testing.T) {
	t.Parallel()
	set := methods.NewSet(pageMethod{"github", "GitHub"}, oidcPageMethod{pageMethod{"oidc", "Acme SSO"}})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
	})
	u, sid := signInUser(t, opts, "joel", 4500, time.Now())
	if err := opts.Users.AddIdentity(context.Background(), users.Identity{UserULID: u.ULID, Method: users.MethodOIDC, Provider: "https://old-sso.example/realms/acme", Subject: "s-old", Name: "joel@old"}); err != nil {
		t.Fatal(err)
	}
	_, _, html := settingsGet(t, hs, sid, "/settings")
	doc := htmltest.Parse(t, html)
	row := `[data-sign-in-row="oidc"]`
	doc.Assert(row+` [data-sign-in-unavailable]`, row+` button[aria-label="Remove Single sign-on sign-in"]:not([disabled])`)
	doc.AssertText(row+` [data-sign-in-for-host]`, "for https://old-sso.example/realms/acme")
	doc.AssertNone(row + ` [data-sign-in-only]`)
}
