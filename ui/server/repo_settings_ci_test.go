package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// fakeCI is a CIService holding integrations in memory.
type fakeCI struct {
	list        []uiserver.CIIntegration
	connectErr  error
	gotValues   map[string]string
	disconnects []string
	gotScopes   []string
	gotBranches []string
	newSecrets  []string
	// secretErr, when set, is what NewWebhookSecret answers.
	secretErr error
}

func (f *fakeCI) Setups() []uiserver.CISetup {
	return []uiserver.CISetup{{Kind: "buildkite", Label: "Buildkite", Fields: []uiserver.CIField{
		{Key: "organization", Label: "Organization slug"}, {Key: "pipeline", Label: "Pipeline slug"},
		{Key: "api_token", Label: "API token", Secret: true},
	}}}
}
func (f *fakeCI) List(context.Context, *registry.Repo) ([]uiserver.CIIntegration, error) {
	return f.list, nil
}
func (f *fakeCI) Connect(_ context.Context, _ *users.User, _ *registry.Repo, kind string, values map[string]string) (uiserver.CIConnected, error) {
	f.gotValues = values
	if f.connectErr != nil {
		return uiserver.CIConnected{}, f.connectErr
	}
	f.list = append(f.list, uiserver.CIIntegration{ID: "01INT", Kind: kind, Label: "Buildkite", Remote: values["organization"] + "/" + values["pipeline"],
		Checks: []string{values["pipeline"]}, WebhookURL: "https://gitstack.test/hooks/buildkite/01INT"})
	return uiserver.CIConnected{ID: "01INT", WebhookSecret: "whsec_1", FetchToken: "gsi_fetch_once"}, nil
}
func (f *fakeCI) Disconnect(_ context.Context, _ *users.User, _ *registry.Repo, id string) error {
	f.disconnects = append(f.disconnects, id)
	f.list = nil
	return nil
}
func (f *fakeCI) NewFetchToken(_ context.Context, _ *users.User, _ *registry.Repo, _ string, scopes, branches []string) (string, error) {
	f.gotScopes, f.gotBranches = scopes, branches
	if len(branches) > 0 && branches[0] == "[" {
		return "", &uiserver.CIConnectError{Message: `invalid branch pattern "["`}
	}
	return "gsi_fetch_twice", nil
}

func (f *fakeCI) NewWebhookSecret(_ context.Context, _ *users.User, _ *registry.Repo, id string) (string, error) {
	f.newSecrets = append(f.newSecrets, id)
	if f.secretErr != nil {
		return "", f.secretErr
	}
	for i := range f.list {
		if f.list[i].ID == id {
			f.list[i].SecretLapsed = false
		}
	}
	return "whsec_2", nil
}

func ciFixture(t *testing.T) (*repoSettingsFixture, *fakeCI) {
	t.Helper()
	ci := &fakeCI{}
	f := newRepoSettingsFixtureWithOptions(t, func(opts *uiserver.Options) { opts.CI = ci })
	return f, ci
}

// postHTML is an htmx post as handle that answers with HTML.
func (f *repoSettingsFixture) postHTML(t *testing.T, handle, path string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (f *repoSettingsFixture) ciPage(t *testing.T, handle string) string {
	t.Helper()
	resp := f.get(t, handle, "/rowan/widgets/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func TestRepoSettingsCIConnectShowsTheFetchTokenOnce(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	html := f.ciPage(t, "rowan")
	for _, want := range []string{`id="ci-checks"`, `data-ci-connect="buildkite"`, `name="api_token" type="password"`, "Not connected"} {
		if !strings.Contains(html, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	status, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/connect", url.Values{
		"kind": {"buildkite"}, "organization": {"acme"}, "pipeline": {"api"}, "api_token": {"bkua_secret"}})
	if status != 200 {
		t.Fatalf("connect = %d", status)
	}
	if ci.gotValues["api_token"] != "bkua_secret" || ci.gotValues["organization"] != "acme" {
		t.Fatalf("connect values = %v", ci.gotValues)
	}
	for _, want := range []string{
		`id="ci"`, `data-ci-integration="01INT"`, "acme/api", `data-ci-fetch-token`, "gsi_fetch_once",
		`data-copy-text="https://gitstack.test/hooks/buildkite/01INT"`, `data-copy-text="whsec_1"`,
		"buildkite:api", `data-ci-status="waiting"`,
	} {
		if !strings.Contains(frag, want) {
			t.Errorf("connect answer missing %q", want)
		}
	}
	if strings.Contains(frag, "<html") || strings.Contains(frag, "bkua_secret") || strings.Contains(frag, "<script") {
		t.Fatal("the connect answer is a whole page, shows the API token, or carries a script")
	}
	// The values to paste, the signing secret and the fetch token among
	// them, sit in ph-no-capture rows: analytics never records them.
	doc := htmltest.Parse(t, frag)
	doc.Assert(`.ph-no-capture[data-ci-value="fetch-token"]`, `.ph-no-capture[data-ci-value="secret"]`)
	if all, covered := doc.Count(`[data-copy-text]`), doc.Count(`.ph-no-capture [data-copy-text]`); all == 0 || covered != all {
		t.Errorf("%d of %d copy buttons are under ph-no-capture", covered, all)
	}
	// The fetch token is never shown again; the rail says connected.
	html = f.ciPage(t, "rowan")
	if strings.Contains(html, "gsi_fetch_once") || !strings.Contains(html, "Buildkite connected") || strings.Contains(html, `data-ci-connect="buildkite"`) {
		t.Fatal("the page after connect shows the fetch token, or misses the connected state")
	}
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/01INT/fetch-token", url.Values{
		"scope": {"tags", "branches"}, "branches": {"release/*, docs"}})
	if !strings.Contains(frag, "gsi_fetch_twice") {
		t.Fatal("a new fetch token is not shown")
	}
	if strings.Join(ci.gotScopes, ",") != "tags,branches" || strings.Join(ci.gotBranches, ",") != "release/*,docs" {
		t.Fatalf("token spec = %v %v", ci.gotScopes, ci.gotBranches)
	}
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/01INT/fetch-token", url.Values{"scope": {"branches"}, "branches": {"["}})
	if !strings.Contains(frag, "data-ci-token-error") || strings.Contains(frag, "gsi_fetch_twice") {
		t.Fatal("a refused token spec is not shown in the form")
	}
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/01INT/disconnect", url.Values{})
	if len(ci.disconnects) != 1 || !strings.Contains(frag, "Disconnected.") || !strings.Contains(frag, `data-ci-connect="buildkite"`) {
		t.Fatalf("disconnect answer: %v\n%s", ci.disconnects, frag)
	}
}

func TestRepoSettingsCIConnectRefusalStaysInTheForm(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	ci.connectErr = &uiserver.CIConnectError{Message: "Buildkite refused the API token.", Field: "api_token"}
	_, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/connect", url.Values{
		"kind": {"buildkite"}, "organization": {"acme"}, "pipeline": {"api"}, "api_token": {"bkua_wrong"}})
	for _, want := range []string{`data-ci-error="api_token"`, "Buildkite refused the API token.", `value="acme"`} {
		if !strings.Contains(frag, want) {
			t.Errorf("refusal missing %q", want)
		}
	}
	if strings.Contains(frag, "bkua_wrong") {
		t.Fatal("the refused API token is echoed back")
	}
}

func TestRepoSettingsCIOwnersOnly(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	// remy reads the repo; the page and its posts are not theirs.
	if html := f.ciPage(t, "remy"); strings.Contains(html, "ci-checks") {
		t.Fatal("a reader sees the CI section")
	}
	if status, _ := f.postHTML(t, "remy", "/rowan/widgets/settings/ci/connect", url.Values{"kind": {"buildkite"}}); status != 404 {
		t.Fatalf("reader connect = %d, want 404", status)
	}
	if ci.gotValues != nil {
		t.Fatal("a reader's connect reached the service")
	}
}

func TestRepoSettingsCIBrokenIntegration(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	ci.list = []uiserver.CIIntegration{{ID: "01INT", Kind: "buildkite", Label: "Buildkite", Remote: "acme/api", Checks: []string{"api"},
		Broken: true, StatusDetail: "Buildkite refused the API token.", WebhookURL: "https://x/hooks/buildkite/01INT"}}
	html := f.ciPage(t, "rowan")
	for _, want := range []string{`data-ci-status="broken"`, `data-ci-broken`, "Buildkite broken"} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// A token or signing secret whose creator no longer administers the repo
// is marked disabled, beside the action that replaces it.
func TestRepoSettingsCICreatorNoLongerAdmin(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	ci.list = []uiserver.CIIntegration{{ID: "01INT", Kind: "buildkite", Label: "Buildkite", Remote: "acme/api", Checks: []string{"api"},
		WebhookURL: "https://x/hooks/buildkite/01INT", TokenLapsed: true, SecretLapsed: true}}
	doc := htmltest.Parse(t, f.ciPage(t, "rowan"))
	doc.Assert(`[data-ci-status="disabled"]`, `[data-ci-token-lapsed]`, `[data-ci-secret-lapsed]`,
		`[data-ci-token-form] [data-ci-new-token]`, `form[action="/rowan/widgets/settings/ci/01INT/webhook-secret"] [data-ci-new-secret]`)
	for sel, want := range map[string]string{
		`[data-ci-token-lapsed]`:  "Disabled: its creator no longer administers this repo",
		`[data-ci-secret-lapsed]`: "Disabled: its creator no longer administers this repo",
	} {
		if got := doc.One(sel).Text(); !strings.Contains(got, want) {
			t.Errorf("%s = %q, want %q", sel, got, want)
		}
	}
	if html := f.ciPage(t, "rowan"); !strings.Contains(html, "Buildkite disabled") {
		t.Error("the rail does not say the integration is disabled")
	}
	_, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/01INT/webhook-secret", url.Values{})
	if len(ci.newSecrets) != 1 || ci.newSecrets[0] != "01INT" {
		t.Fatalf("new secret calls = %v", ci.newSecrets)
	}
	after := htmltest.Parse(t, frag)
	if after.Count(`[data-ci-secret-lapsed]`) != 0 || !strings.Contains(frag, `data-copy-text="whsec_2"`) || !strings.Contains(frag, "data-ci-notice") {
		t.Fatalf("after a new secret the section still marks it, or misses the new one:\n%s", frag)
	}
}

// A New secret that fails says so by the button, and the secret stays
// marked disabled.
func TestRepoSettingsCINewSecretFailureSays(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	ci.list = []uiserver.CIIntegration{{ID: "01INT", Kind: "buildkite", Label: "Buildkite", Remote: "acme/api", Checks: []string{"api"},
		WebhookURL: "https://x/hooks/buildkite/01INT", SecretLapsed: true}}
	ci.secretErr = errors.New("db: injected failure")
	_, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/01INT/webhook-secret", url.Values{})
	doc := htmltest.Parse(t, frag)
	if doc.Count(`[data-ci-secret-error]`) != 1 || !strings.Contains(doc.One(`[data-ci-secret-error]`).Text(), "Could not make the secret. Try again.") {
		t.Fatalf("a failed New secret does not say so:\n%s", frag)
	}
	if doc.Count(`[data-ci-notice]`) != 0 || doc.Count(`[data-ci-secret-lapsed]`) != 1 {
		t.Fatalf("a failed New secret shows a notice, or drops the disabled mark:\n%s", frag)
	}
}

// The signing secret is shown once, when it is made (connect or New
// secret), as the fetch token is; the page never shows it again, and New
// secret is always there to replace a lost one.
func TestRepoSettingsCISigningSecretShownOnce(t *testing.T) {
	t.Parallel()
	f, _ := ciFixture(t)
	_, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/connect", url.Values{
		"kind": {"buildkite"}, "organization": {"acme"}, "pipeline": {"api"}, "api_token": {"bkua_secret"}})
	if got := htmltest.Parse(t, frag).Count(`[data-ci-value="secret"] [data-copy-text="whsec_1"]`); got != 1 {
		t.Fatalf("the connect answer shows the signing secret %d times, want once:\n%s", got, frag)
	}
	html := f.ciPage(t, "rowan")
	if strings.Contains(html, "whsec_1") {
		t.Fatal("the page after connect shows the signing secret again")
	}
	page := htmltest.Parse(t, html)
	page.Assert(`[data-ci-new-secret]`)
	if page.Count(`[data-ci-secret-lapsed]`) != 0 {
		t.Fatal("a secret whose maker administers the repo is marked disabled")
	}
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/ci/01INT/webhook-secret", url.Values{})
	if !strings.Contains(frag, `data-copy-text="whsec_2"`) {
		t.Fatalf("a new signing secret is not shown:\n%s", frag)
	}
	if html := f.ciPage(t, "rowan"); strings.Contains(html, "whsec_2") {
		t.Fatal("the page after New secret shows the signing secret again")
	}
}

// Under a policy.star the required checks are its check(...) names: the
// section links to the script and says how to ask for a pipeline's check
// there, never pointing at a [checks] table that would be invalid beside it.
func TestRepoSettingsCIBesideScript(t *testing.T) {
	t.Parallel()
	f, ci := ciFixture(t)
	commitOnMain(t, f.bare, map[string]string{
		".gitstack/policy.star": "def review(r):\n    return [check(\"buildkite:api\")]\n",
	})
	ci.list = []uiserver.CIIntegration{{ID: "01INT", Kind: "buildkite", Label: "Buildkite", Remote: "acme/api", Checks: []string{"api"},
		WebhookURL: "https://x/hooks/buildkite/01INT"}}
	html := f.ciPage(t, "rowan")
	for _, want := range []string{
		`data-ci-policy-script`,
		`href="/rowan/widgets/blob/main/.gitstack/policy.star"`,
		`check(&#34;buildkite:api&#34;)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	text := htmltest.Parse(t, html).Text()
	for _, gone := range []string{"Require their checks in the [checks] table", "is in required under [checks]"} {
		if strings.Contains(text, gone) {
			t.Errorf("page beside a script says %q", gone)
		}
	}
}
