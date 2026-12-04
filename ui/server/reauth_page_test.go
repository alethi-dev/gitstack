package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// pageMethod is a sign-in method as the page sees it: a name and a label.
type pageMethod struct{ name, label string }

func (m pageMethod) Name() string                                 { return m.name }
func (m pageMethod) Label() string                                { return m.label }
func (pageMethod) Usable() bool                                   { return true }
func (pageMethod) Has(context.Context, *users.User) (bool, error) { return true, nil }
func (pageMethod) Works(users.Identity) bool                      { return true }
func (pageMethod) BeginReauth(http.ResponseWriter, *http.Request, methods.Reauth) (methods.Step, error) {
	return methods.Step{}, nil
}

func reauthPageGet(t *testing.T, base, query string, cookie *http.Cookie) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/login/reauth?"+query, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// The page offers the account's own methods, each a plain POST to
// /auth/reauth carrying the session's CSRF token, the method and next.
func TestReauthPageListsTheAccountsMethods(t *testing.T) {
	t.Parallel()
	var asked string
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReauthMethods = func(_ context.Context, u *users.User) ([]methods.Method, error) {
			asked = u.Handle
			return []methods.Method{pageMethod{"github", "GitHub"}, pageMethod{"dev", "Local dev"}}, nil
		}
	})
	_, cookie := seedFeedbackUserWithHandle(t, opts, "joel", false)
	next := "/login/cli?h=abc"

	res, html := reauthPageGet(t, hs.URL, "next="+url.QueryEscape(next), cookie)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body=%s", res.StatusCode, html)
	}
	if res.Header.Get("X-Frame-Options") != "DENY" || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: X-Frame-Options %q, Cache-Control %q", res.Header.Get("X-Frame-Options"), res.Header.Get("Cache-Control"))
	}
	if asked != "joel" {
		t.Errorf("methods asked for %q; want joel", asked)
	}
	doc := htmltest.Parse(t, html)
	doc.AssertText(`#gs-auth-title`, "Sign in again as joel")
	for _, m := range []string{"github", "dev"} {
		form := `form[method="post"][action="/auth/reauth"][hx-boost="false"]:has(input[name="method"][value="` + m + `"])`
		doc.Assert(
			form+` input[name="csrf"][value="csrf-feedback"]`,
			form+` input[name="next"][value="`+next+`"]`,
			form+` button[data-reauth-method="`+m+`"]`,
		)
	}
	doc.Assert(`form:has(input[value="dev"]) input[name="handle"]`)
	doc.AssertNone(`[data-reauth-error]`)
	if strings.Contains(html, "<script>") {
		t.Error("page has an inline script")
	}
}

func TestReauthPageShowsTheRefusal(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReauthMethods = func(context.Context, *users.User) ([]methods.Method, error) {
			return []methods.Method{pageMethod{"dev", "Local dev"}}, nil
		}
	})
	_, cookie := seedFeedbackUserWithHandle(t, opts, "joel", false)
	for code, want := range map[string]string{
		"reauth_wrong_account": "That sign-in was for another account.",
		"cancelled":            "Sign-in was cancelled.",
		"csrf_invalid":         "This page was out of date. Try again.",
		"invalid_request":      "That sign-in method is not available for this account.",
		"something_else":       "Sign-in failed.",
	} {
		_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings&err="+code, cookie)
		htmltest.Parse(t, html).AssertText(`[data-reauth-error="`+code+`"]`, want)
	}
}

// A method the page has no form for yet is not offered.
func TestReauthPageSkipsAMethodWithNoForm(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReauthMethods = func(context.Context, *users.User) ([]methods.Method, error) {
			return []methods.Method{pageMethod{"password", "Password"}, pageMethod{"dev", "Local dev"}}, nil
		}
	})
	_, cookie := seedFeedbackUserWithHandle(t, opts, "joel", false)
	_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings", cookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(`input[name="method"][value="dev"]`)
	doc.AssertNone(`input[name="method"][value="password"]`)
}

// The OIDC provider is a button that leaves for it, named by its label,
// and its refusals name it.
func TestReauthPageOffersTheOIDCProvider(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReauthMethods = func(context.Context, *users.User) ([]methods.Method, error) {
			return []methods.Method{pageMethod{"oidc", "Acme SSO"}}, nil
		}
		o.SignInMethods = func() methods.Set { return methods.NewSet(pageMethod{"oidc", "Acme SSO"}) }
	})
	_, cookie := seedFeedbackUserWithHandle(t, opts, "joel", false)
	_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings", cookie)
	doc := htmltest.Parse(t, html)
	form := `form[method="post"][action="/auth/reauth"][hx-boost="false"]:has(input[name="method"][value="oidc"])`
	doc.Assert(form + ` button[data-reauth-method="oidc"].gs-btn-secondary svg`)
	doc.AssertText(form+` button`, "Continue with Acme SSO")
	for code, want := range map[string]string{
		"oidc_reauth_stale":  "Acme SSO did not ask you to sign in again. Use another method.",
		"oidc_unavailable":   "Acme SSO can't be reached right now. Try again in a minute.",
		"oidc_token_invalid": "Acme SSO sign-in failed. Try again.",
	} {
		_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings&err="+code, cookie)
		htmltest.Parse(t, html).AssertText(`[data-reauth-error="`+code+`"]`, want)
	}
}

// An account with no method this server offers (one an operator made, or
// one whose only method was removed) is told so, and where to turn, with
// no form. Connect GitHub and the signup link send such an account here
// too; the check is not skipped for it.
func TestReauthPageWithNoMethod(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.ReauthMethods = func(context.Context, *users.User) ([]methods.Method, error) { return nil, nil }
	})
	_, cookie := seedFeedbackUserWithHandle(t, opts, "joel", false)
	_, html := reauthPageGet(t, hs.URL, "next=%2Fsettings", cookie)
	doc := htmltest.Parse(t, html)
	doc.AssertText(`[data-reauth-error="no_sign_in_method"]`, "This account has no sign-in method this server offers. Ask the server's operator for a recovery link.")
	doc.AssertNone(`form[action="/auth/reauth"]`)
}

// Signed out, the page sends the browser to sign in, back to next: a fresh
// sign-in is recent.
func TestReauthPageSignedOutGoesToSignIn(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	res, _ := reauthPageGet(t, hs.URL, "next="+url.QueryEscape("/login/cli?h=abc"), nil)
	want := "/login?next=" + url.QueryEscape("/login/cli?h=abc")
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != want {
		t.Errorf("status %d, Location %q; want 302 to %q", res.StatusCode, res.Header.Get("Location"), want)
	}
}
