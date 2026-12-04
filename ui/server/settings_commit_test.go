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

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

const (
	joelGitHubNoreply   = "4102+joel-gh@users.noreply.github.com"
	joelGitStackNoreply = "joel@users.noreply.gitstack.example"
)

// commitServer is signInServer on the gitstack.example host, with joel
// signed in with GitHub (two verified emails) as of authedAt.
func commitServer(t *testing.T, authedAt time.Time) (*httptest.Server, server.Options, *signInAudit, *users.User, string) {
	t.Helper()
	audit := &signInAudit{}
	set := methods.NewSet(pageMethod{"github", "GitHub"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
		o.Audit = audit.record
		o.NoreplyHost = "gitstack.example"
	})
	u, err := opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{
		ID: 4102, Login: "joel-gh", DisplayName: "Joel Holsteen", VerifiedEmails: []string{"joel@work.example", "joel@home.example"},
	}, "joel", ""))
	if err != nil {
		t.Fatal(err)
	}
	return hs, opts, audit, u, signInSession(t, opts, u, authedAt)
}

// commitPost POSTs the section's form as htmx from session sid: the
// status, the HX-Redirect and the body.
func commitPost(t *testing.T, hs *httptest.Server, sid string, form url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/settings/commit-identity", strings.NewReader(form.Encode()))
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
	return res.StatusCode, res.Header.Get("HX-Redirect"), string(body)
}

func storedCommit(t *testing.T, opts server.Options, u *users.User) (string, string) {
	t.Helper()
	got, ok := opts.Users.ByULID(context.Background(), u.ULID)
	if !ok {
		t.Fatal("user gone")
	}
	return got.CommitName, got.CommitEmail
}

// The section lists the default first, the other noreply, then the
// verified emails, with the default selected and the author line it makes.
func TestSettingsCommit_Section(t *testing.T) {
	t.Parallel()
	hs, _, _, _, sid := commitServer(t, time.Now())
	_, _, html := settingsGet(t, hs, sid, "/settings")
	doc := htmltest.Parse(t, html)
	doc.Assert(`#commit-identity form[hx-post="/settings/commit-identity"]`,
		`#gs-commit-name[placeholder="Joel Holsteen"][value=""]`,
		`#gs-commit-email option[value="`+joelGitHubNoreply+`"][selected][data-kind="GitHub noreply"]`,
		`#gs-commit-email option[value="`+joelGitStackNoreply+`"][data-kind="GitStack noreply"]`,
		`#gs-commit-email option[value="joel@home.example"][data-kind="Verified email"]`,
		`#gs-commit-email option[value="joel@work.example"]`)
	for _, want := range []string{
		`<code class="truncate font-console-mono text-[12px] text-console-ink-80" data-commit-preview>Joel Holsteen &lt;` + joelGitHubNoreply + `&gt;</code>`,
		`data-settings-rail-text>GitHub noreply<`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Index(html, `value="`+joelGitHubNoreply+`"`) > strings.Index(html, `value="`+joelGitStackNoreply+`"`) {
		t.Error("the default is not listed first")
	}
}

// A save stores the name and the email, answers with the section saved and
// its rail line, and audits the new email; the default email is stored as
// the default.
func TestSettingsCommit_Save(t *testing.T) {
	t.Parallel()
	hs, opts, audit, u, sid := commitServer(t, time.Now())
	status, _, frag := commitPost(t, hs, sid, url.Values{"name": {"  Joel  H "}, "email": {joelGitStackNoreply}})
	if status != http.StatusOK {
		t.Fatalf("save = %d; body=%s", status, frag)
	}
	if name, email := storedCommit(t, opts, u); name != "Joel H" || email != joelGitStackNoreply {
		t.Fatalf("stored (%q, %q); want (Joel H, %s)", name, email, joelGitStackNoreply)
	}
	for _, want := range []string{`data-commit-saved`, `Joel H &lt;` + joelGitStackNoreply + `&gt;`, `id="settings-rail-commit-identity"`, `hx-swap-oob="true"`, `data-settings-rail-text>GitStack noreply<`} {
		if !strings.Contains(frag, want) {
			t.Errorf("fragment missing %q", want)
		}
	}
	if len(audit.rows) != 1 || audit.rows[0] != u.ULID+" auth.commit_email user:"+u.ULID || audit.args[0]["email"] != joelGitStackNoreply {
		t.Errorf("audit = %v %v", audit.rows, audit.args)
	}

	// A verified email; then the default again, stored as "" so it
	// follows the account. The display name as the name is the default too.
	if status, _, frag := commitPost(t, hs, sid, url.Values{"name": {"Joel H"}, "email": {"Joel@Work.example"}}); status != http.StatusOK || !strings.Contains(frag, `data-settings-rail-text>Verified email<`) {
		t.Fatalf("verified = %d; body=%s", status, frag)
	}
	if _, email := storedCommit(t, opts, u); email != "joel@work.example" {
		t.Fatalf("stored email %q; want joel@work.example", email)
	}
	commitPost(t, hs, sid, url.Values{"name": {"Joel Holsteen"}, "email": {joelGitHubNoreply}})
	if name, email := storedCommit(t, opts, u); name != "" || email != "" {
		t.Fatalf("back to the default = (%q, %q); want both empty", name, email)
	}
	if len(audit.rows) != 3 {
		t.Errorf("audit rows = %v; want one per email change", audit.rows)
	}
}

// A GitHub login with capitals: the default reads as the default, so it
// is selected, the rail names it, a name-only save needs no recent
// sign-in and audits nothing, and the default email is stored as the
// default.
func TestSettingsCommit_CapitalizedLogin(t *testing.T) {
	t.Parallel()
	audit := &signInAudit{}
	set := methods.NewSet(pageMethod{"github", "GitHub"})
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.SignInMethods = func() methods.Set { return set }
		o.Audit = audit.record
		o.NoreplyHost = "gitstack.example"
	})
	u, err := opts.Users.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 4103, Login: "Joel-GH", DisplayName: "Joel"}, "joel", ""))
	if err != nil {
		t.Fatal(err)
	}
	stale := signInSession(t, opts, u, time.Now().Add(-sessions.RecentAuth-time.Minute))
	const def = "4103+joel-gh@users.noreply.github.com"

	_, _, html := settingsGet(t, hs, stale, "/settings")
	htmltest.Parse(t, html).Assert(`#gs-commit-email option[value="` + def + `"][selected][data-kind="GitHub noreply"]`)
	if !strings.Contains(html, `data-settings-rail-text>GitHub noreply<`) {
		t.Error("the rail does not name the GitHub noreply")
	}

	status, redirect, frag := commitPost(t, hs, stale, url.Values{"name": {"Joel H"}, "email": {def}})
	if status != http.StatusOK || redirect != "" || !strings.Contains(frag, `data-commit-saved`) {
		t.Fatalf("name-only save from a stale session = %d, HX-Redirect %q; want saved; body=%s", status, redirect, frag)
	}
	if name, email := storedCommit(t, opts, u); name != "Joel H" || email != "" {
		t.Fatalf("stored (%q, %q); want the name and the default email as \"\"", name, email)
	}
	if len(audit.rows) != 0 {
		t.Errorf("a name-only save audited %v", audit.rows)
	}
}

// Only a listed email is taken, and only a name git can carry; a refusal
// stores nothing and shows why.
func TestSettingsCommit_Refusals(t *testing.T) {
	t.Parallel()
	hs, opts, audit, u, sid := commitServer(t, time.Now())
	for _, tc := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"name": {""}, "email": {"someone@else.example"}}, "Pick one of the listed emails."},
		{url.Values{"name": {""}, "email": {"bob@users.noreply.gitstack.example"}}, "Pick one of the listed emails."},
		{url.Values{"name": {"Joel <x>"}, "email": {joelGitStackNoreply}}, "Use a name of up to 100 characters, without &lt; or &gt;."},
	} {
		status, _, frag := commitPost(t, hs, sid, tc.form)
		if status != http.StatusOK || !strings.Contains(frag, `data-commit-error>`) || !strings.Contains(frag, tc.want) {
			t.Errorf("%v = %d; want the error %q; body=%s", tc.form, status, tc.want, frag)
		}
		if strings.Contains(frag, `data-commit-saved`) {
			t.Errorf("%v: refused but shown saved", tc.form)
		}
	}
	if name, email := storedCommit(t, opts, u); name != "" || email != "" || len(audit.rows) != 0 {
		t.Errorf("refusals stored (%q, %q), audited %v", name, email, audit.rows)
	}
}

// A new email needs a recent sign-in: a stale session goes to
// re-authenticate and comes back to the form as it sent it. The name alone
// needs none.
func TestSettingsCommit_EmailNeedsRecentAuth(t *testing.T) {
	t.Parallel()
	hs, opts, _, u, sid := commitServer(t, time.Now().Add(-sessions.RecentAuth-time.Minute))
	status, redirect, _ := commitPost(t, hs, sid, url.Values{"name": {"Joel H"}, "email": {"joel@work.example"}})
	if status != http.StatusNoContent || !strings.HasPrefix(redirect, "/login/reauth?next=") {
		t.Fatalf("stale save = %d, HX-Redirect %q; want the re-authentication page", status, redirect)
	}
	if name, email := storedCommit(t, opts, u); name != "" || email != "" {
		t.Fatalf("a stale save stored (%q, %q)", name, email)
	}
	next, _ := url.ParseQuery(strings.TrimPrefix(redirect, "/login/reauth?"))
	back := next.Get("next")
	if !strings.HasPrefix(back, "/settings?") || !strings.HasSuffix(back, "#commit-identity") {
		t.Fatalf("next = %q; want the section", back)
	}
	_, _, html := settingsGet(t, hs, sid, back)
	htmltest.Parse(t, html).Assert(`#gs-commit-name[value="Joel H"]`, `#gs-commit-email option[value="joel@work.example"][selected]`)

	// The name alone saves from the same stale session.
	if status, _, frag := commitPost(t, hs, sid, url.Values{"name": {"Joel H"}, "email": {joelGitHubNoreply}}); status != http.StatusOK || !strings.Contains(frag, `data-commit-saved`) {
		t.Fatalf("stale name-only save = %d; body=%s", status, frag)
	}
	if name, email := storedCommit(t, opts, u); name != "Joel H" || email != "" {
		t.Fatalf("stored (%q, %q); want the name and the default email", name, email)
	}
}
