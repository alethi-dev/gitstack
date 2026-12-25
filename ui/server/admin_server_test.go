package server_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// adminServerEnv is a server with stored settings, Connect GitHub on the
// stand-in for GitHub, and an admin and a member signed in.
type adminServerEnv struct {
	base     string
	settings *settings.Store
	gh       *fakegithub.GitHub
	admin    string // session id
	member   string
}

func newAdminServerEnv(t *testing.T, env map[string]string, more ...func(*uiserver.Options)) *adminServerEnv {
	t.Helper()
	gh, err := fakegithub.New(fakegithub.Options{CallbackURL: "https://git.example/auth/github/callback"})
	if err != nil {
		t.Fatal(err)
	}
	e := &adminServerEnv{gh: gh}
	_, hs, opts := testutil.NewTestServerWithDB(t, func(opts *uiserver.Options, sqlDB *sql.DB) {
		st, err := settings.Open(t.Context(), sqlDB, "admin-server-key", settings.Options{Env: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		}})
		if err != nil {
			t.Fatal(err)
		}
		e.settings = st
		opts.ServerSettings = st
		opts.PublicURL = "https://git.example"
		opts.GitHubManifest = uiserver.GitHubManifestFlow{
			WebBase: gh.ManifestWebBase(), APIBase: gh.ManifestAPIBase(),
			Client: &http.Client{Transport: gh.Transport()},
		}
		for _, f := range more {
			f(opts)
		}
	})
	e.base = hs.URL
	_, e.admin = seedInviteUser(t, opts, "root", true)
	_, e.member = seedInviteUser(t, opts, "member", false)
	return e
}

func TestAdminServerIsForAdmins(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	if resp, _ := getWithSession(t, e.base, "/admin/server", e.member); resp.StatusCode != http.StatusNotFound {
		t.Errorf("member GET = %d; want 404", resp.StatusCode)
	}
	if resp, _ := postForm(t, e.base, "/admin/server/signup", e.member, "csrf-member", url.Values{"mode": {"open"}}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("member POST = %d; want 404", resp.StatusCode)
	}
	if v := e.settings.Value(settings.SignupMode); v != "" {
		t.Errorf("a member's POST stored signup mode %q", v)
	}
}

func TestAdminServerSignupMode(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	resp, body := getWithSession(t, e.base, "/admin/server", e.admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d", resp.StatusCode)
	}
	doc := htmltest.Parse(t, body)
	doc.Assert(`#signup input[name="mode"][value="closed"][checked]`, `#usage [data-admin-server-usage-payload]`, `#github [data-admin-server-github-start]`)
	if strings.Contains(body, "—") {
		t.Error("the page has an em dash")
	}

	resp, frag := postForm(t, e.base, "/admin/server/signup", e.admin, "csrf-root", url.Values{"mode": {"open"}}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(frag, "data-admin-server-saved") {
		t.Fatalf("POST = %d\n%s", resp.StatusCode, frag)
	}
	if v := e.settings.Value(settings.SignupMode); v != "open" {
		t.Errorf("signup mode = %q; want open", v)
	}
	if resp, _ := postForm(t, e.base, "/admin/server/signup", e.admin, "csrf-root", url.Values{"mode": {"allowlist"}}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("allowlist POST = %d; want 400 (env only)", resp.StatusCode)
	}
}

// Choosing Anyone while passkey signup would admit anyone shows a warning
// under the choice; Invited only, or a server whose passkey signup is off,
// shows none.
func TestAdminServerWarnsOfOpenPasskeySignup(t *testing.T) {
	e := newAdminServerEnv(t, nil, func(o *uiserver.Options) { o.PasskeySignupOpen = true })
	_, frag := postForm(t, e.base, "/admin/server/signup", e.admin, "csrf-root", url.Values{"mode": {"open"}}, true)
	const warning = "GITSTACK_PASSKEY_SIGNUP is on, so anyone can make an account with only a passkey."
	if !strings.Contains(frag, "data-admin-server-signup-warning") || !strings.Contains(frag, warning) {
		t.Fatalf("open with passkey signup: no warning\n%s", frag)
	}
	if _, body := getWithSession(t, e.base, "/admin/server", e.admin); !strings.Contains(body, warning) {
		t.Errorf("the page does not keep the warning")
	}
	if _, frag := postForm(t, e.base, "/admin/server/signup", e.admin, "csrf-root", url.Values{"mode": {"closed"}}, true); strings.Contains(frag, "data-admin-server-signup-warning") {
		t.Errorf("closed: a warning\n%s", frag)
	}
	off := newAdminServerEnv(t, nil)
	if _, frag := postForm(t, off.base, "/admin/server/signup", off.admin, "csrf-root", url.Values{"mode": {"open"}}, true); strings.Contains(frag, "data-admin-server-signup-warning") {
		t.Errorf("passkey signup off: a warning\n%s", frag)
	}
}

func TestAdminServerShowsEnvSettingsReadOnly(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, map[string]string{"GITSTACK_SIGNUP_MODE": "open"})
	_, body := getWithSession(t, e.base, "/admin/server", e.admin)
	doc := htmltest.Parse(t, body)
	doc.Assert(`#signup fieldset[disabled]`, `#signup [data-admin-server-env]`)
	doc.AssertText(`#signup [data-admin-server-env]`, "Set by GITSTACK_SIGNUP_MODE")
	if resp, _ := postForm(t, e.base, "/admin/server/signup", e.admin, "csrf-root", url.Values{"mode": {"closed"}}, true); resp.StatusCode != http.StatusConflict {
		t.Errorf("POST over env = %d; want 409", resp.StatusCode)
	}
}

var (
	manifestAction = regexp.MustCompile(`action="([^"]+)"`)
	manifestJSON   = regexp.MustCompile(`name="manifest" value="([^"]+)"`)
)

// The Connect GitHub round trip: Create, GitHub's page, the callback's
// confirm page with the owner, Use this App stores it; Disconnect drops it.
func TestAdminServerConnectGitHub(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	resp, frag := postForm(t, e.base, "/admin/server/github/start", e.admin, "csrf-root", url.Values{"owner": {"org"}, "org": {"acme"}}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start = %d\n%s", resp.StatusCode, frag)
	}
	htmltest.Parse(t, frag).Assert(`#github form[data-admin-server-github-continue]`)
	htmltest.Parse(t, frag).AssertText(`[data-admin-server-github-pending-owner]`, "@acme")
	action, manifest := manifestAction.FindStringSubmatch(frag), manifestJSON.FindStringSubmatch(frag)
	if action == nil || manifest == nil {
		t.Fatalf("start fragment has no GitHub form:\n%s", frag)
	}
	target := htmlUnescape(action[1])
	if !strings.HasPrefix(target, fakegithub.Path+"/organizations/acme/settings/apps/new?state=") {
		t.Fatalf("form action = %s", target)
	}

	// GitHub's page, then its Create, which sends the browser back.
	created := httptest.NewRecorder()
	u, _ := url.Parse(target)
	e.gh.Handler().ServeHTTP(created, formRequest(fakegithub.Path+"/settings/apps/create", url.Values{
		"manifest": {htmlUnescape(manifest[1])}, "state": {u.Query().Get("state")}, "owner": {"acme"},
	}))
	back, err := url.Parse(created.Header().Get("Location"))
	if err != nil || back.Path != "/admin/server/github/callback" {
		t.Fatalf("GitHub sent the browser to %q", created.Header().Get("Location"))
	}

	// Another session cannot take the step.
	if resp, _ := getWithSession(t, e.base, back.RequestURI(), e.member); resp.StatusCode != http.StatusNotFound {
		t.Errorf("callback as the member = %d; want 404", resp.StatusCode)
	}
	resp, page := getWithSession(t, e.base, back.RequestURI(), e.admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback = %d\n%s", resp.StatusCode, page)
	}
	htmltest.Parse(t, page).AssertText(`[data-admin-server-github="owner"]`, "@acme")
	if e.settings.HasStoredGitHubApp() {
		t.Fatal("the App was stored before the admin confirmed it")
	}

	resp, _ = postForm(t, e.base, "/admin/server/github/confirm", e.admin, "csrf-root", url.Values{"state": {back.Query().Get("state")}}, true)
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("HX-Redirect") != "/admin/server#github" {
		t.Fatalf("confirm = %d %q", resp.StatusCode, resp.Header.Get("HX-Redirect"))
	}
	if !e.settings.HasStoredGitHubApp() || e.settings.Value(settings.GitHubAppOwner) != "acme" || e.settings.Value(settings.GitHubAppPrivateKey) == "" {
		t.Fatal("confirm did not store the App")
	}
	_, body := getWithSession(t, e.base, "/admin/server", e.admin)
	doc := htmltest.Parse(t, body)
	doc.Assert(`#github [data-admin-server-github-connected]`, `#github [data-settings-confirm] [data-admin-server-github-disconnect-confirm]`)
	// The name, with the slug under it.
	if name := e.settings.Value(settings.GitHubAppName); name == "" {
		t.Error("confirm did not store the App's name")
	} else {
		doc.AssertText(`#github [data-admin-server-github="app"]`, name)
	}
	// The state is spent.
	if resp, _ := postForm(t, e.base, "/admin/server/github/confirm", e.admin, "csrf-root", url.Values{"state": {back.Query().Get("state")}}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("second confirm = %d; want 404", resp.StatusCode)
	}

	resp, _ = postForm(t, e.base, "/admin/server/github/disconnect", e.admin, "csrf-root", nil, true)
	if resp.StatusCode != http.StatusOK || e.settings.HasStoredGitHubApp() || e.settings.Value(settings.GitHubAppPrivateKey) != "" {
		t.Errorf("disconnect = %d; stored %v", resp.StatusCode, e.settings.HasStoredGitHubApp())
	}
}

func TestAdminServerGitHubOff(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithDB(t, func(opts *uiserver.Options, sqlDB *sql.DB) {
		st, err := settings.Open(t.Context(), sqlDB, "k", settings.Options{Env: func(string) (string, bool) { return "", false }})
		if err != nil {
			t.Fatal(err)
		}
		opts.ServerSettings = st
		opts.GitHubManifest = uiserver.GitHubManifestFlow{Off: "GitHub can only reach this server at a public address."}
	})
	_, sid := seedInviteUser(t, opts, "root", true)
	_, body := getWithSession(t, hs.URL, "/admin/server", sid)
	doc := htmltest.Parse(t, body)
	doc.Assert(`#github [data-admin-server-github-off]`)
	doc.AssertNone(`#github [data-admin-server-github-start]`)
	if resp, _ := postForm(t, hs.URL, "/admin/server/github/start", sid, "csrf-root", nil, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("start while off = %d; want 404", resp.StatusCode)
	}
}

func formRequest(target string, form url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

// htmlUnescape undoes templ's attribute escaping.
func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&#34;", `"`, "&quot;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">").Replace(s)
}

// Continue on GitHub's owner choice: your account drops a typed org, and
// Organization needs a valid name, shown on the field when it is missing.
func TestAdminServerGitHubOwnerChoice(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	_, frag := postForm(t, e.base, "/admin/server/github/start", e.admin, "csrf-root", url.Values{"owner": {"me"}, "org": {"acme"}}, true)
	action := manifestAction.FindStringSubmatch(frag)
	if action == nil || !strings.HasPrefix(htmlUnescape(action[1]), fakegithub.Path+"/settings/apps/new?state=") {
		t.Fatalf("your account went to %v\n%s", action, frag)
	}
	htmltest.Parse(t, frag).AssertText(`[data-admin-server-github-pending-owner]`, "Your account")

	for _, tc := range []struct{ org, want string }{
		{"", "Enter the organization's name on GitHub."},
		{"not an org!", "That isn't a GitHub organization name."},
	} {
		resp, frag := postForm(t, e.base, "/admin/server/github/start", e.admin, "csrf-root", url.Values{"owner": {"org"}, "org": {tc.org}}, true)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("org %q = %d", tc.org, resp.StatusCode)
		}
		doc := htmltest.Parse(t, frag)
		doc.AssertText(`[data-admin-server-org-error]`, tc.want)
		doc.Assert(`#gs-github-owner-org[checked]`, `#github [data-admin-server-github-start]`)
		doc.AssertNone(`form[data-admin-server-github-continue]`)
	}
}

// The hosted trial's switch: only where it can apply (the hosted service
// with plan enforcement), off by default, and saved on change.
func TestAdminServerTrialSwitch(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	_, body := getWithSession(t, e.base, "/admin/server", e.admin)
	if htmltest.Parse(t, body).Has(`#trial`) {
		t.Error("a self-host shows the trial switch")
	}
	if resp, _ := postForm(t, e.base, "/admin/server/trial", e.admin, "csrf-root", url.Values{"trial": {"on"}}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("self-host POST = %d; want 404", resp.StatusCode)
	}

	e = newAdminServerEnv(t, nil, func(o *uiserver.Options) { o.TrialAvailable = true })
	_, body = getWithSession(t, e.base, "/admin/server", e.admin)
	htmltest.Parse(t, body).Assert(`#trial input[name="trial"][value="off"][checked]`)
	if resp, _ := postForm(t, e.base, "/admin/server/trial", e.member, "csrf-member", url.Values{"trial": {"on"}}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("member POST = %d; want 404", resp.StatusCode)
	}
	if resp, _ := postForm(t, e.base, "/admin/server/trial", e.admin, "csrf-root", url.Values{"trial": {"maybe"}}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad value POST = %d; want 400", resp.StatusCode)
	}
	resp, frag := postForm(t, e.base, "/admin/server/trial", e.admin, "csrf-root", url.Values{"trial": {"on"}}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(frag, "data-admin-server-saved") {
		t.Fatalf("POST on = %d\n%s", resp.StatusCode, frag)
	}
	if !e.settings.PrivateTrialOn() {
		t.Fatal("the trial is not on after turning it on")
	}
	htmltest.Parse(t, frag).Assert(`#trial input[name="trial"][value="on"][checked]`)
	if resp, _ := postForm(t, e.base, "/admin/server/trial", e.admin, "csrf-root", url.Values{"trial": {"off"}}, true); resp.StatusCode != http.StatusOK || e.settings.PrivateTrialOn() {
		t.Errorf("POST off = %d, on = %v; want it off", resp.StatusCode, e.settings.PrivateTrialOn())
	}
}

// The homepage section picks the page visitors get, at once and both ways.
// The original is live until an admin picks the other, and a self-host,
// which serves no homepage, has no section.
func TestAdminServerHomepageSwitch(t *testing.T) {
	t.Parallel()
	const original, factory = `[data-home]`, `[data-home-factory]`
	e := newAdminServerEnv(t, nil, func(o *uiserver.Options) { o.Hosted = false })
	_, body := getWithSession(t, e.base, "/admin/server", e.admin)
	if htmltest.Parse(t, body).Has(`#homepage`) {
		t.Error("a self-host shows the homepage switch")
	}
	if resp, _ := postForm(t, e.base, "/admin/server/homepage", e.admin, "csrf-root", url.Values{"homepage": {"factory"}}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("self-host POST = %d; want 404", resp.StatusCode)
	}

	e = newAdminServerEnv(t, nil)
	// visitor is what everyone but an admin gets: one page, no switch.
	visitor := func(want, not string) {
		t.Helper()
		for path, page := range map[string]string{
			"/": want, "/marketing": want, "/logos": want, "/marketing?home=other": want,
			// A link to one page shows it whichever is live.
			"/marketing?home=original": original, "/marketing?home=factory": factory, "/?home=factory": factory,
		} {
			_, body := siteGet(t, e.base+path, "")
			doc := htmltest.Parse(t, body)
			doc.Assert(page, `link[rel="canonical"][href="https://gitstack.sh/"]`)
			doc.AssertNone(`[data-home-preview]`)
			if page == want {
				doc.AssertNone(not)
			}
		}
		_, body := getWithSession(t, e.base, "/marketing", e.member)
		doc := htmltest.Parse(t, body)
		doc.Assert(want)
		doc.AssertNone(not, `[data-home-preview]`)
	}
	// admin opens either page, and sees which one is live.
	admin := func(live string) {
		t.Helper()
		for query, want := range map[string]string{"?home=original": original, "?home=factory": factory, "": map[string]string{"original": original, "factory": factory}[live]} {
			_, body := getWithSession(t, e.base, "/marketing"+query, e.admin)
			htmltest.Parse(t, body).Assert(want,
				`[data-home-preview] a[aria-current="page"]`,
				`[data-home-preview] a[href="/marketing?home=`+live+`"] [data-home-preview-live]`,
				`[data-home-preview] a[href="/admin/server#homepage"]`)
		}
	}
	visitor(original, factory)
	admin("original")
	_, body = getWithSession(t, e.base, "/admin/server", e.admin)
	htmltest.Parse(t, body).Assert(
		`#homepage input[name="homepage"][value="original"][checked]`,
		`#homepage a[href="/marketing?home=factory"]`,
	)

	if resp, _ := postForm(t, e.base, "/admin/server/homepage", e.member, "csrf-member", url.Values{"homepage": {"factory"}}, true); resp.StatusCode != http.StatusNotFound {
		t.Errorf("member POST = %d; want 404", resp.StatusCode)
	}
	if resp, _ := postForm(t, e.base, "/admin/server/homepage", e.admin, "csrf-root", url.Values{"homepage": {"other"}}, true); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad value POST = %d; want 400", resp.StatusCode)
	}
	visitor(original, factory)

	for _, page := range []struct{ key, want, not string }{{"factory", factory, original}, {"original", original, factory}} {
		resp, frag := postForm(t, e.base, "/admin/server/homepage", e.admin, "csrf-root", url.Values{"homepage": {page.key}}, true)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s = %d\n%s", page.key, resp.StatusCode, frag)
		}
		htmltest.Parse(t, frag).Assert(`#homepage input[value="`+page.key+`"][checked]`, `#homepage [data-admin-server-saved]`)
		visitor(page.want, page.not)
		admin(page.key)
	}
}

// The usage ping is off until the admin turns it on; the section names
// where it sends and shows the payload, and its env variable makes it
// read only.
func TestAdminServerUsagePing(t *testing.T) {
	t.Parallel()
	const pingURL = "http://127.0.0.1:9/v1/ping/gitstack"
	e := newAdminServerEnv(t, nil, func(o *uiserver.Options) {
		o.UsagePingURL = pingURL
		o.UsagePayload = func(context.Context) (string, error) { return `{"instance_id": "id-1"}`, nil }
	})
	_, body := getWithSession(t, e.base, "/admin/server", e.admin)
	doc := htmltest.Parse(t, body)
	doc.Assert(`#usage input[name="on"]:not([checked])`)
	doc.AssertText(`#usage [data-admin-server-usage-url]`, pingURL)
	doc.AssertText(`#usage [data-admin-server-usage-payload]`, `{"instance_id": "id-1"}`)

	resp, frag := postForm(t, e.base, "/admin/server/usage", e.admin, "csrf-root", url.Values{"on": {"on"}}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(frag, "data-admin-server-saved") || !strings.Contains(frag, pingURL) {
		t.Fatalf("POST on = %d\n%s", resp.StatusCode, frag)
	}
	if v := e.settings.Value(settings.UsagePing); v != "on" {
		t.Errorf("usage ping = %q; want on", v)
	}
	if _, frag := postForm(t, e.base, "/admin/server/usage", e.admin, "csrf-root", url.Values{}, true); !strings.Contains(frag, "data-admin-server-saved") {
		t.Fatalf("POST off:\n%s", frag)
	}
	if v := e.settings.Value(settings.UsagePing); v != "off" {
		t.Errorf("usage ping = %q; want off", v)
	}

	byEnv := newAdminServerEnv(t, map[string]string{"GITSTACK_USAGE_PING": "on"})
	_, body = getWithSession(t, byEnv.base, "/admin/server", byEnv.admin)
	doc = htmltest.Parse(t, body)
	doc.Assert(`#usage input[name="on"][checked][disabled]`)
	doc.AssertText(`#usage [data-admin-server-env]`, "Set by GITSTACK_USAGE_PING")
}

// TestAdminServerShowsInternals pins where the Server internals went: a
// closed disclosure at the foot of /admin/server, with the runtime and
// application blocks, the rail marking Server; the Overview no longer has
// it.
func TestAdminServerShowsInternals(t *testing.T) {
	t.Parallel()
	e := newAdminServerEnv(t, nil)
	resp, body := getWithSession(t, e.base, "/admin/server", e.admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d", resp.StatusCode)
	}
	doc := htmltest.Parse(t, body)
	internals := doc.One(`details[data-admin-internals]`)
	if _, open := internals.LookupAttr("open"); open {
		t.Error("Server internals start open")
	}
	for _, want := range []string{"Server internals", "go version", "goroutines", "uptime", "admins", "feature requests", "bug reports"} {
		if !strings.Contains(internals.Text(), want) {
			t.Errorf("Server internals missing %q", want)
		}
	}
	doc.Assert(`[data-settings-rail-item="server"][aria-current="page"]`)
	if got := strings.TrimSpace(doc.One(`[data-settings-rail] h1 + span`).Text()); got != "git.example" {
		t.Errorf("rail host = %q; want the public URL's host", got)
	}
	if _, overview := getWithSession(t, e.base, "/admin", e.admin); strings.Contains(overview, "data-admin-internals") {
		t.Error("the Overview still has Server internals")
	}
}

// The audit log sits above Server internals: the newest admin changes as
// sentences by default, the sign-ins and everything (CI connector rows
// too) behind the filter, each segment counting what it lists.
func TestAdminServerAuditLog(t *testing.T) {
	t.Parallel()
	var limit int
	e := newAdminServerEnv(t, nil, func(o *uiserver.Options) {
		o.AdminAudit = func(ctx context.Context, n int) ([]adminstate.AuditEntry, error) {
			limit = n
			return []adminstate.AuditEntry{
				{ID: "1", Actor: "root", Action: "auth.reauth", TargetType: "user", TargetID: "01J", CreatedAt: "2026-11-28T12:00:00Z"},
				{ID: "2", Actor: "root", Action: "user.patch", TargetType: "user", TargetID: "ops", Args: `{"is_admin":true}`, CreatedAt: "2026-11-28T11:00:00Z"},
				{ID: "3", Actor: "ops", Action: "cli_login.approve", TargetType: "device", TargetID: "01D", CreatedAt: "2026-11-28T10:00:00Z"},
				{ID: "4", Actor: "buildkite", Action: "integration.push", TargetType: "repo", TargetID: "01R", Args: `{"repo":"acme/api"}`, CreatedAt: "2026-11-28T09:00:00Z"},
			}, nil
		}
	})
	_, body := getWithSession(t, e.base, "/admin/server", e.admin)
	doc := htmltest.Parse(t, body)
	if limit != 200 {
		t.Errorf("audit read %d rows; want 200", limit)
	}
	var ids []string
	for _, sec := range doc.All(`main section[id]`) {
		ids = append(ids, sec.Attr("id"))
	}
	if got := strings.Join(ids, " "); !strings.HasSuffix(got, "usage client-ip audit") {
		t.Errorf("sections = %q; want Client IP and the audit log after the usage ping", got)
	}
	doc.Assert(`#audit ~ details[data-admin-internals]`)
	audit := doc.One(`#audit`)
	for key, want := range map[string]string{"admin": "Admin actions1", "signins": "Sign-ins2", "all": "All4"} {
		seg := audit.One(`[data-admin-segment="` + key + `"]`)
		if got := strings.Join(strings.Fields(seg.Text()), ""); got != strings.ReplaceAll(want, " ", "") {
			t.Errorf("segment %s = %q; want %q", key, got, want)
		}
	}
	audit.Assert(`[data-admin-segment="admin"][aria-current="page"][href="/admin/server#audit"]`, `[data-admin-segment="all"][href="/admin/server?audit=all#audit"]`)
	rows := audit.All(`[data-admin-audit-row]`)
	if len(rows) != 1 || rows[0].Attr("data-admin-audit-row") != "user.patch" {
		t.Fatalf("admin rows = %d", len(rows))
	}
	if got := strings.Join(strings.Fields(rows[0].One(`[data-admin-audit-says]`).Text()), " "); got != "made @ops an admin" {
		t.Errorf("action = %q", got)
	}
	assertTextHas(t, rows[0], "@root")
	assertTextHas(t, rows[0], "user ops")

	_, body = getWithSession(t, e.base, "/admin/server?audit=signins", e.admin)
	audit = htmltest.Parse(t, body).One(`#audit`)
	audit.Assert(`[data-admin-segment="signins"][aria-current="page"]`)
	var got []string
	for _, r := range audit.All(`[data-admin-audit-row]`) {
		got = append(got, r.Attr("data-admin-audit-row"))
	}
	if strings.Join(got, " ") != "auth.reauth cli_login.approve" {
		t.Errorf("sign-in rows = %q", got)
	}

	// Without the provider, there is no audit log.
	plain := newAdminServerEnv(t, nil)
	_, body = getWithSession(t, plain.base, "/admin/server", plain.admin)
	htmltest.Parse(t, body).AssertNone(`#audit`)
}
