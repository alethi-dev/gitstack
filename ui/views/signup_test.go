package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/theme"
	"github.com/alethi-dev/gitstack/ui/views"
)

func render(t *testing.T, ctx context.Context, c templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	if err := c.Render(ctx, &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

// The handle check's fragment fills the status slot beside the label and
// replaces the hint under the field out of band. A refused handle marks
// its tag data-handle-bad, which reddens the field; the fragment carries no
// script.
func TestSignupHandleCheckFragment(t *testing.T) {
	for _, tc := range []struct {
		state, tag, hint string
		bad              bool
	}{
		{state: "free", tag: "Available"},
		{state: "taken", tag: "Taken", bad: true},
		{state: "reserved", tag: "Reserved", bad: true},
		{state: "invalid", tag: "Invalid", hint: "Lowercase letters, numbers and single hyphens, up to 39 characters.", bad: true},
		{state: views.SignupHandleLimited, tag: "Rate limited", hint: "Try again in a few seconds."},
		{state: views.SignupHandleEmpty},
	} {
		t.Run(tc.state, func(t *testing.T) {
			html := render(t, context.Background(), views.SignupHandleCheck(tc.state))
			if strings.Contains(html, "<script") {
				t.Errorf("fragment carries a script: %s", html)
			}
			doc := htmltest.Parse(t, html)
			tag := doc.One(`[data-handle-state="` + tc.state + `"]`)
			if got := tag.Text(); got != tc.tag {
				t.Errorf("tag = %q; want %q", got, tc.tag)
			}
			if got := doc.Has(`[data-handle-bad]`); got != tc.bad {
				t.Errorf("data-handle-bad = %v; want %v", got, tc.bad)
			}
			hint := doc.One(`p#gs-signup-handle-hint[hx-swap-oob="true"]`)
			if got := hint.Text(); got != tc.hint {
				t.Errorf("hint = %q; want %q", got, tc.hint)
			}
		})
	}
}

// The confirm page shows the handle as a path on the server's host, the
// GitHub account as a row, and the check's answer for a prefilled handle
// in place (no out-of-band marker on a full page).
func TestSignupConfirmPagePanel(t *testing.T) {
	html := render(t, context.Background(), views.SignupConfirmPage(views.SignupConfirmData{
		GitHubLogin: "octo", Handle: "admin", HandleState: "reserved", PublicHost: "gitstack.sh",
		InviterHandle: "alice",
	}))
	doc := htmltest.Parse(t, html)
	if got := doc.One(`[data-signup-github-login]`).Text(); !strings.Contains(got, "octo") {
		t.Errorf("account row = %q", got)
	}
	if !strings.Contains(html, "gitstack.sh/") {
		t.Errorf("handle field lacks the host prefix")
	}
	doc.One(`#gs-signup-handle-state [data-handle-state="reserved"][data-handle-bad]`)
	if doc.Has(`#gs-signup-handle-hint[hx-swap-oob]`) {
		t.Errorf("full-page hint is marked out of band")
	}
	if got := doc.One(`[role="img"][aria-label]`).Attr("aria-label"); got != "Step 2 of 2" {
		t.Errorf("step bar = %q", got)
	}
	if got := doc.One(`[data-signup-invited]`).Text(); !strings.Contains(got, "@alice") {
		t.Errorf("inviter line = %q", got)
	}
}

// The link to an account the person has submits a form of its own, so
// Enter in the handle field still creates the account; without CanLink
// it is not offered.
func TestSignupConfirmPageLink(t *testing.T) {
	html := render(t, context.Background(), views.SignupConfirmPage(views.SignupConfirmData{GitHubLogin: "octo", CanLink: true}))
	doc := htmltest.Parse(t, html)
	if got := doc.One(`button[data-signup-link]`).Attr("form"); got != "gs-signup-link" {
		t.Errorf("link button submits %q; want the link form", got)
	}
	doc.One(`form#gs-signup-link[action="/signup/confirm"] input[name="action"][value="link"]`)
	if got := doc.One(`form[action="/signup/confirm"]:not(#gs-signup-link) button[type="submit"]:not([form])`).Text(); !strings.Contains(got, "Create account") {
		t.Errorf("the picker's own submit button = %q; want Create account", got)
	}
	plain := htmltest.Parse(t, render(t, context.Background(), views.SignupConfirmPage(views.SignupConfirmData{GitHubLogin: "octo"})))
	if plain.Has(`[data-signup-link]`) || plain.Has(`#gs-signup-link`) {
		t.Error("the link is offered without CanLink")
	}
}

// The link's sign-in shows the GitHub account to add and the server's
// other ways in, each back to /signup/link; never GitHub.
func TestSignupLinkPage(t *testing.T) {
	html := render(t, context.Background(), views.SignupLinkPage(views.SignupLinkData{
		GitHubLogin: "octo", Next: "%2Fsignup%2Flink", OIDC: "Acme SSO", Passkeys: true, DevAuth: true,
	}))
	doc := htmltest.Parse(t, html)
	if got := doc.One(`[data-signup-github-login]`).Text(); !strings.Contains(got, "octo") {
		t.Errorf("account row = %q", got)
	}
	if got := doc.One(`a[data-oidc-signin]`).Attr("href"); got != "/auth/oidc/start?next=%2Fsignup%2Flink" {
		t.Errorf("OIDC sign-in = %q", got)
	}
	if got := doc.One(`[data-passkey-signin]`).Attr("data-next"); got != "/signup/link" {
		t.Errorf("passkey next = %q", got)
	}
	doc.One(`#gs-dev-login-form[data-next="%2Fsignup%2Flink"]`)
	if strings.Contains(html, "/auth/github/start") {
		t.Error("the link's sign-in offers GitHub")
	}
	if got := doc.One(`a[data-signup-link-back]`).Attr("href"); got != "/signup/confirm" {
		t.Errorf("back link = %q", got)
	}
	doc.AssertNone(`[data-signup-link-refused]`)

	// A signup that may not make an account says why and goes back to the
	// login page instead.
	refused := htmltest.Parse(t, render(t, context.Background(), views.SignupLinkPage(views.SignupLinkData{
		GitHubLogin: "octo", Next: "%2Fsignup%2Flink", Passkeys: true,
		RefusedMsg: "Creating an account this way needs an invite.", BackURL: "/login?err=invite_required",
	})))
	refused.AssertText(`[data-signup-link-refused]`, "Creating an account this way needs an invite.")
	if a := refused.One(`a[data-signup-link-back]`); a.Attr("href") != "/login?err=invite_required" || !strings.Contains(a.Text(), "Back to sign in") {
		t.Errorf("back link = %q %q", a.Attr("href"), a.Text())
	}
}

// The link's last step names both accounts; Add GitHub posts the session's
// token, and "Sign in as someone else" posts its own form.
func TestSignupLinkConfirmPage(t *testing.T) {
	doc := htmltest.Parse(t, render(t, context.Background(), views.SignupLinkConfirmPage(views.SignupLinkConfirmData{
		GitHubLogin: "octo", Handle: "nia", CSRF: "tok",
	})))
	if got := doc.One(`h1`).Text(); got != "Add @octo to @nia?" {
		t.Errorf("heading = %q", got)
	}
	doc.One(`form[method="post"][action="/signup/link"]:not([id]) input[name="csrf"][value="tok"]`)
	doc.One(`form[method="post"][action="/signup/link"]:not([id]) button[data-signup-link-add]:not([form])`)
	if got := doc.One(`button[data-signup-link-switch]`).Attr("form"); got != "gs-signup-link-switch" {
		t.Errorf("switch button submits %q", got)
	}
	doc.One(`form#gs-signup-link-switch input[name="action"][value="switch"]`)
	doc.One(`form#gs-signup-link-switch input[name="csrf"][value="tok"]`)
}

// The invite pages follow the visitor's theme like the sign-in page.
func TestInviteLandingFollowsTheme(t *testing.T) {
	ctx := theme.WithTheme(context.Background(), theme.Light)
	for name, c := range map[string]templ.Component{
		"valid":   views.InviteLanding(views.InviteLandingData{InviterName: "Alice", InviterHandle: "alice", ExpiresAt: "May 1, 2026", GitHubOAuth: true}),
		"invalid": views.InviteLandingInvalid(),
	} {
		html := render(t, ctx, c)
		doc := htmltest.Parse(t, html)
		if got := doc.One(`html`).Attr("data-theme"); got != theme.Light {
			t.Errorf("%s: data-theme = %q", name, got)
		}
		if strings.Contains(html, "#0e1116") {
			t.Errorf("%s: page still paints a fixed dark background", name)
		}
	}
}

// The invite landing offers each way to an account the server has, and
// says plainly when it has none: GitHub is not the only one.
func TestInviteLandingWays(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                      string
		d                         views.InviteLandingData
		github, create, noAccount bool
	}{
		// Production: GitHub sign-in, passkey signup off.
		{name: "GitHub", d: views.InviteLandingData{GitHubOAuth: true}, github: true},
		{name: "GitHub and a passkey", d: views.InviteLandingData{GitHubOAuth: true, CreateAccount: true}, github: true, create: true},
		{name: "a passkey, no GitHub", d: views.InviteLandingData{CreateAccount: true}, create: true},
		{name: "neither", d: views.InviteLandingData{}, noAccount: true},
	} {
		html := render(t, ctx, views.InviteLanding(tc.d))
		if got := strings.Contains(html, "data-invite-continue"); got != tc.github {
			t.Errorf("%s: Continue with GitHub %v; want %v", tc.name, got, tc.github)
		}
		if got := strings.Contains(html, "data-invite-create"); got != tc.create {
			t.Errorf("%s: Create account %v; want %v", tc.name, got, tc.create)
		}
		if got := strings.Contains(html, "cannot create an account from this invite"); got != tc.noAccount {
			t.Errorf("%s: no-account note %v; want %v", tc.name, got, tc.noAccount)
		}
		if strings.Contains(html, "GitHub sign-in configured") {
			t.Errorf("%s: the page still says invites need GitHub", tc.name)
		}
	}
}

// A provider named Google draws Google's G beside its name; any other
// provider draws the generic ID card.
func TestOIDCMarkFollowsTheName(t *testing.T) {
	for name, wantGoogle := range map[string]bool{"Google": true, "Acme SSO": false} {
		html := render(t, context.Background(), views.SignupLinkPage(views.SignupLinkData{
			GitHubLogin: "octo", Next: "%2Fsignup%2Flink", OIDC: name,
		}))
		btn := htmltest.Parse(t, html).One(`a[data-oidc-signin]`)
		if got := btn.Has(`[data-google-mark]`); got != wantGoogle {
			t.Errorf("%s button has the Google mark = %v, want %v", name, got, wantGoogle)
		}
	}
}

// TestGoogleMarkHasBothThemes pins the G's two drawings: one color for the
// dark theme, Google's four for the light one (base.css hides the other).
func TestGoogleMarkHasBothThemes(t *testing.T) {
	html := render(t, context.Background(), views.GoogleMark("size-3.5"))
	doc := htmltest.Parse(t, html)
	doc.Assert(`[data-google-mark][class~="size-3.5"] svg.gs-google-g-mono[fill="currentColor"]`, `[data-google-mark] svg.gs-google-g-color path[fill="#4285F4"]`)
	doc.AssertNone(`[data-google-mark].bg-white`, `svg.gs-google-g-mono path[fill]`)
}
