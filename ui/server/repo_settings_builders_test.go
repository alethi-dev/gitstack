package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// fakeBuilders is a BuildersService holding builders in memory.
type fakeBuilders struct {
	list       []uiserver.Builder
	callsCheck bool
	createErr  error
	created    []uiserver.BuilderSpec
	updated    map[string]uiserver.BuilderChange
	deleted    []string
	tested     []string
	testAns    int
	testErr    error
}

func (f *fakeBuilders) Kinds(*registry.Repo) []uiserver.BuilderKind {
	return []uiserver.BuilderKind{
		{Kind: "github", Label: "GitHub Actions", Unavailable: "Link the repository to GitHub first.", TimeoutMinutes: 60,
			Fields: []uiserver.BuilderField{{Key: "workflow", Label: "Workflow file"}}},
		{Kind: "buildkite", Label: "Buildkite", TimeoutMinutes: 90, Fields: []uiserver.BuilderField{
			{Key: "organization", Label: "Organization slug"}, {Key: "pipeline", Label: "Pipeline slug"},
			{Key: "api_token", Label: "API token", Secret: true}}},
		{Kind: "webhook", Label: "Webhook", TimeoutMinutes: 20, Fields: []uiserver.BuilderField{{Key: "url", Label: "Builder URL"}}},
	}
}
func (f *fakeBuilders) List(context.Context, *registry.Repo) ([]uiserver.Builder, error) {
	return f.list, nil
}
func (f *fakeBuilders) PolicyCallsCheck(context.Context, *registry.Repo) bool { return f.callsCheck }
func (f *fakeBuilders) Create(_ context.Context, _ *users.User, _ *registry.Repo, spec uiserver.BuilderSpec) (uiserver.BuilderCreated, error) {
	f.created = append(f.created, spec)
	if f.createErr != nil {
		return uiserver.BuilderCreated{}, f.createErr
	}
	f.list = append(f.list, uiserver.Builder{Name: spec.Name, Kind: spec.Kind, Label: "Webhook", Remote: spec.Settings["url"],
		TimeoutMinutes: int(spec.Timeout / time.Minute), Delivery: "no_deliveries", UsedBy: []string{}})
	return uiserver.BuilderCreated{WebhookSecret: "whsec_1", Token: "gsi_once"}, nil
}
func (f *fakeBuilders) Update(_ context.Context, _ *users.User, _ *registry.Repo, name string, c uiserver.BuilderChange) error {
	if f.updated == nil {
		f.updated = map[string]uiserver.BuilderChange{}
	}
	f.updated[name] = c
	return nil
}
func (f *fakeBuilders) Delete(_ context.Context, _ *users.User, _ *registry.Repo, name string) error {
	f.deleted = append(f.deleted, name)
	f.list = nil
	return nil
}
func (f *fakeBuilders) Test(_ context.Context, _ *registry.Repo, name string) (int, error) {
	f.tested = append(f.tested, name)
	return f.testAns, f.testErr
}
func (f *fakeBuilders) NewToken(context.Context, *users.User, *registry.Repo, string) (string, error) {
	return "gsi_twice", nil
}
func (f *fakeBuilders) NewSecret(context.Context, *users.User, *registry.Repo, string) (string, error) {
	return "whsec_2", nil
}

func buildersFixture(t *testing.T) (*repoSettingsFixture, *fakeBuilders) {
	t.Helper()
	b := &fakeBuilders{}
	f := newRepoSettingsFixtureWithOptions(t, func(opts *uiserver.Options) { opts.Builders = b })
	return f, b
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

func (f *repoSettingsFixture) settingsPage(t *testing.T, handle string) string {
	t.Helper()
	resp := f.get(t, handle, "/rowan/widgets/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func TestRepoSettingsBuildersAddWebhookShowsSecretsOnce(t *testing.T) {
	t.Parallel()
	f, b := buildersFixture(t)
	page := htmltest.Parse(t, f.settingsPage(t, "rowan"))
	page.Assert(`#builders[data-settings-section="builders"]`, `[data-settings-rail-item="builders"]`, `[data-builders-add-form]`,
		`input[name="kind"][value="buildkite"][checked]`, `[data-builder-kind-fields="github"] [data-builder-kind-unavailable]`,
		`input[name="webhook.timeout"][value="20"]`, `input[name="buildkite.timeout"][value="90"]`)
	page.AssertNone(`[data-builders-empty-warning]`, `#ci-checks`)
	if got := page.One(`[data-settings-rail-item="builders"]`).Text(); !strings.Contains(got, "Builders") || !strings.Contains(got, "None") {
		t.Errorf("rail = %q", got)
	}

	status, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/builders", url.Values{
		"name": {"triage-bot"}, "kind": {"webhook"}, "webhook.url": {"https://triage.acme.dev/gitstack"}, "webhook.timeout": {"25"},
		"buildkite.organization": {"ignored"}})
	if status != 200 {
		t.Fatalf("add = %d", status)
	}
	if len(b.created) != 1 {
		t.Fatalf("created = %v", b.created)
	}
	if got := b.created[0]; got.Name != "triage-bot" || got.Kind != "webhook" || got.Settings["url"] != "https://triage.acme.dev/gitstack" ||
		got.Timeout != 25*time.Minute || len(got.Settings) != 1 {
		t.Fatalf("spec = %+v", got)
	}
	doc := htmltest.Parse(t, frag)
	doc.Assert(`#builders-section`, `[data-builder-created="triage-bot"]`,
		`[data-builder-created] [data-ci-value="secret"] [data-copy-text="whsec_1"]`,
		`[data-builder-created] [data-ci-value="token"] [data-copy-text="gsi_once"]`,
		`[data-builder-created] [data-ci-value="checks-api"]`,
		`[data-builder="triage-bot"] [data-builder-status="no_deliveries"]`,
		`[data-builder="triage-bot"] [data-builder-test]`)
	if got := doc.One(`#settings-rail-builders[hx-swap-oob="true"]`).Text(); !strings.Contains(got, "1 builder") {
		t.Errorf("the add answer's rail entry = %q", got)
	}
	if strings.Contains(frag, "<html") || strings.Contains(frag, "<script") {
		t.Fatal("the add answer is a whole page or carries a script")
	}
	if all, covered := doc.Count(`[data-copy-text]`), doc.Count(`.ph-no-capture [data-copy-text]`); all == 0 || covered != all {
		t.Errorf("%d of %d copy buttons are under ph-no-capture", covered, all)
	}
	html := f.settingsPage(t, "rowan")
	if strings.Contains(html, "whsec_1") || strings.Contains(html, "gsi_once") {
		t.Fatal("the page after the add shows the signing secret or the token again")
	}
	if !strings.Contains(html, "1 builder") {
		t.Error("the rail does not count the builder")
	}
}

func TestRepoSettingsBuildersRefusalStaysInTheForm(t *testing.T) {
	t.Parallel()
	f, b := buildersFixture(t)
	b.createErr = &uiserver.BuilderError{Message: "Buildkite refused the API token.", Field: "api_token"}
	_, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/builders", url.Values{
		"name": {"bk"}, "kind": {"buildkite"}, "buildkite.organization": {"acme"}, "buildkite.pipeline": {"api"},
		"buildkite.api_token": {"bkua_wrong"}, "buildkite.timeout": {"90"}})
	doc := htmltest.Parse(t, frag)
	doc.Assert(`details[data-builders-add][open]`, `[data-builder-add-error="api_token"]`, `input[name="kind"][value="buildkite"][checked]`,
		`input[name="buildkite.organization"][value="acme"]`, `input[name="name"][value="bk"]`)
	if strings.Contains(frag, "bkua_wrong") {
		t.Fatal("the refused API token is echoed back")
	}
	// A timeout that is not a number never reaches the service.
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/builders", url.Values{
		"name": {"hook"}, "kind": {"webhook"}, "webhook.url": {"https://x.test"}, "webhook.timeout": {"soon"}})
	if len(b.created) != 1 || !strings.Contains(frag, `data-builder-add-error="timeout_minutes"`) {
		t.Fatalf("a bad timeout: created %d, answer:\n%s", len(b.created), frag)
	}
}

func TestRepoSettingsBuildersListEditTestRemove(t *testing.T) {
	t.Parallel()
	f, b := buildersFixture(t)
	b.list = []uiserver.Builder{
		{Name: "gha", Kind: "github", Label: "GitHub Actions", Remote: "gitstack.yml", Settings: map[string]string{"workflow": "gitstack.yml"},
			TimeoutMinutes: 60, Delivery: "ok", UsedBy: []string{"build", "lint"}},
		{Name: "triage-bot", Kind: "webhook", Label: "Webhook", Remote: "https://triage.acme.dev/gitstack",
			Settings: map[string]string{"url": "https://triage.acme.dev/gitstack"}, TimeoutMinutes: 20,
			Delivery: "last_delivery_failed", DeliveryError: "the builder answered 500", DeliveryAt: time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339),
			UsedBy: []string{}},
	}
	page := htmltest.Parse(t, f.settingsPage(t, "rowan"))
	page.AssertText(`[data-builder="gha"] [data-builder-used-by]`, "build, lint")
	page.Assert(`[data-builder="gha"] [data-builder-status="ok"]`, `[data-builder="triage-bot"] [data-builder-status="last_delivery_failed"]`,
		`[data-builder="gha"] input[name="s.workflow"][value="gitstack.yml"]`, `[data-builder="gha"] input[name="timeout"][value="60"]`)
	page.AssertNone(`[data-builder="gha"] [data-builder-test]`, `[data-builder="gha"] [data-builder-new-secret]`, `input[name="name"][value="gha"]`)
	if got := page.One(`[data-builder="triage-bot"] [data-builder-error]`).Text(); !strings.Contains(got, "the builder answered 500") || !strings.Contains(got, "3 minutes ago") {
		t.Errorf("failed delivery line = %q", got)
	}
	if got := page.One(`[data-settings-rail-item="builders"]`).Text(); !strings.Contains(got, "triage-bot last delivery failed") {
		t.Errorf("rail = %q", got)
	}
	// Remove asks first, naming the checks the base branch's policy.star
	// asks for.
	if got := page.One(`[data-builder="gha"] [data-builder-remove]`).Attr("data-builder-remove-message"); !strings.Contains(got, "for build and lint") {
		t.Errorf("gha remove message = %q", got)
	}
	if got := page.One(`[data-builder="triage-bot"] [data-builder-remove]`).Attr("data-builder-remove-message"); got != "" {
		t.Errorf("an unused builder's remove asks: %q", got)
	}
	if strings.Contains(page.Text(), "token expired") {
		t.Error("a builder's token never expires, so no status says it did")
	}

	_, frag := f.postHTML(t, "rowan", "/rowan/widgets/settings/builders/gha/update", url.Values{"s.workflow": {"ci.yml"}, "timeout": {"45"}})
	if c := b.updated["gha"]; c.Settings["workflow"] != "ci.yml" || c.Timeout != 45*time.Minute {
		t.Fatalf("update = %+v", c)
	}
	htmltest.Parse(t, frag).Assert(`details[data-builder="gha"][open]`, `[data-builders-notice]`)

	b.testAns = 204
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/builders/triage-bot/test", url.Values{})
	doc := htmltest.Parse(t, frag)
	doc.AssertText(`details[data-builder="triage-bot"][open] [data-builder-tested="ok"]`, "It answered 204.")
	b.testAns, b.testErr = 0, errors.New("dial tcp: connection refused")
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/builders/triage-bot/test", url.Values{})
	htmltest.Parse(t, frag).AssertText(`[data-builder-tested="failed"]`, "Could not reach it: dial tcp: connection refused")

	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/builders/triage-bot/token", url.Values{})
	htmltest.Parse(t, frag).Assert(`details[data-builder="triage-bot"][open] [data-builder-once="token"] [data-copy-text="gsi_twice"]`)
	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/builders/triage-bot/secret", url.Values{})
	htmltest.Parse(t, frag).Assert(`[data-builder-once="secret"] [data-copy-text="whsec_2"]`)

	_, frag = f.postHTML(t, "rowan", "/rowan/widgets/settings/builders/gha/delete", url.Values{})
	if len(b.deleted) != 1 || b.deleted[0] != "gha" || !strings.Contains(frag, "Removed gha.") {
		t.Fatalf("delete: %v\n%s", b.deleted, frag)
	}
}

// The empty state warns only when policy.star asks for a check.
func TestRepoSettingsBuildersEmptyWarnsOnlyWhenChecksWait(t *testing.T) {
	t.Parallel()
	f, b := buildersFixture(t)
	b.callsCheck = true
	page := htmltest.Parse(t, f.settingsPage(t, "rowan"))
	page.AssertText(`[data-builders-empty-warning]`, "A check() in policy.star has nothing to run it, so the reviews that need it cannot land.")
	if got := page.All(`[data-settings-rail-item="builders"] [data-tone]`)[0].Attr("data-tone"); got != "amber" {
		t.Errorf("rail tone = %q", got)
	}
}

func TestRepoSettingsBuildersOwnersOnly(t *testing.T) {
	t.Parallel()
	f, b := buildersFixture(t)
	if html := f.settingsPage(t, "remy"); strings.Contains(html, `id="builders"`) {
		t.Fatal("a reader sees the Builders section")
	}
	if status, _ := f.postHTML(t, "remy", "/rowan/widgets/settings/builders", url.Values{"kind": {"webhook"}, "name": {"x"}}); status != 404 {
		t.Fatalf("reader add = %d, want 404", status)
	}
	if status, _ := f.postHTML(t, "remy", "/rowan/widgets/settings/builders/gha/delete", url.Values{}); status != 404 {
		t.Fatalf("reader delete = %d, want 404", status)
	}
	if len(b.created) != 0 || len(b.deleted) != 0 {
		t.Fatal("a reader's post reached the service")
	}
}
