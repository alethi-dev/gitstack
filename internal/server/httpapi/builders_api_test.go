package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// linkGitHub links tester/demo to a GitHub repo through an installation.
func linkGitHub(t *testing.T, c ciTestServer) {
	t.Helper()
	if err := c.srv.repos.(interface {
		SetGitHubLink(ctx context.Context, ns, name string, link registry.GitHubLink) error
	}).SetGitHubLink(context.Background(), "tester", "demo", registry.GitHubLink{Owner: "acme", Repo: "demo", RepoID: 77, InstallationID: 9}); err != nil {
		t.Fatal(err)
	}
}

func TestBuildersAPI(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.ciConnectors["webhook"] = webhook.CI{PublicURL: "https://gitstack.test", AllowPrivate: true, AllowLoopback: true}
	const base = "/api/v1/repos/tester/demo/builders"

	// Only an owner manages builders.
	if status, _ := c.do(t, "GET", "dev2-token", base, nil); status != 403 {
		t.Fatalf("reader list = %d, want 403", status)
	}
	if status, _ := c.do(t, "POST", "dev2-token", base, map[string]any{"name": "x", "kind": "webhook"}); status != 403 {
		t.Fatalf("reader create = %d, want 403", status)
	}
	// Names, timeouts and settings are checked before anything is stored.
	for _, tc := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"name": "Bad Name", "kind": "webhook", "settings": map[string]string{"url": "https://ci.example.com/x"}}, "invalid_name"},
		{map[string]any{"name": "hook", "kind": "webhook", "timeout_minutes": 2000, "settings": map[string]string{"url": "https://ci.example.com/x"}}, "invalid_timeout"},
		{map[string]any{"name": "hook", "kind": "webhook", "timeout_minutes": 0, "settings": map[string]string{"url": "https://ci.example.com/x"}}, "invalid_timeout"},
		{map[string]any{"name": "hook", "kind": "webhook", "settings": map[string]string{"url": "ftp://ci.example.com/x"}}, "invalid_settings"},
		{map[string]any{"name": "hook", "kind": "circleci"}, "unknown_kind"},
		{map[string]any{"name": "gha", "kind": "github", "settings": map[string]string{"workflow": "ci.yml"}}, "no_github_link"},
	} {
		status, got := c.do(t, "POST", "test-token", base, tc.body)
		if errObj, _ := got["error"].(map[string]any); status/100 != 4 || errObj["code"] != tc.code {
			t.Errorf("create %v = %d %v, want %s", tc.body, status, got, tc.code)
		}
	}

	// A webhook builder: its secret and token are shown once.
	status, got := c.do(t, "POST", "test-token", base, map[string]any{"name": "triage-bot", "kind": "webhook", "timeout_minutes": 30,
		"settings": map[string]string{"url": "https://ci.example.com/hook"}})
	if status != 201 {
		t.Fatalf("create = %d %v", status, got)
	}
	b := got["builder"].(map[string]any)
	if b["name"] != "triage-bot" || b["kind"] != "webhook" || b["timeout_minutes"] != float64(30) || got["webhook_secret"] == "" ||
		!strings.HasPrefix(got["token"].(string), "gsi_") || b["webhook_url"] != nil {
		t.Fatalf("created = %v", got)
	}
	if scopes := b["token_scopes"].([]any); len(scopes) != 2 || scopes[1] != "checks" {
		t.Fatalf("token scopes = %v", scopes)
	}
	// A Buildkite builder gets its own webhook URL; a second builder of
	// the same name is refused.
	status, got = c.do(t, "POST", "test-token", base, map[string]any{"name": "bk", "kind": "buildkite",
		"settings": map[string]string{"organization": "acme", "pipeline": "api", "api_token": "bkua_test"}})
	if status != 201 || !strings.HasPrefix(got["builder"].(map[string]any)["webhook_url"].(string), "https://gitstack.test/hooks/buildkite/") ||
		got["builder"].(map[string]any)["timeout_minutes"] != float64(90) {
		t.Fatalf("buildkite create = %d %v", status, got)
	}
	if status, got := c.do(t, "POST", "test-token", base, map[string]any{"name": "bk", "kind": "webhook",
		"settings": map[string]string{"url": "https://ci.example.com/other"}}); status != 409 || got["error"].(map[string]any)["code"] != "name_taken" {
		t.Fatalf("duplicate name = %d %v", status, got)
	}
	// A GitHub builder needs the repo's GitHub link, and names a workflow.
	linkGitHub(t, c)
	status, got = c.do(t, "POST", "test-token", base, map[string]any{"name": "gha", "kind": "github",
		"settings": map[string]string{"workflow": ".github/workflows/ci.yml"}})
	if status != 201 || got["webhook_secret"] != nil || got["builder"].(map[string]any)["settings"].(map[string]any)["workflow"] != "ci.yml" {
		t.Fatalf("github create = %d %v", status, got)
	}

	status, list := c.do(t, "GET", "test-token", base, nil)
	items, _ := list["builders"].([]any)
	if status != 200 || len(items) != 3 {
		t.Fatalf("list = %d %v", status, list)
	}
	if raw, _ := json.Marshal(list); strings.Contains(string(raw), "bkua_test") || strings.Contains(string(raw), "webhook_secret") {
		t.Fatalf("the list shows a secret: %s", raw)
	}

	// A builder is never renamed: policy.star names it. Its own name and
	// a new timeout are fine.
	status, got = c.do(t, "PATCH", "test-token", base+"/triage-bot", map[string]any{"name": "triage"})
	if errObj, _ := got["error"].(map[string]any); status != 422 || errObj["code"] != "rename_refused" ||
		!strings.Contains(errObj["message"].(string), "remove it and add it again") {
		t.Fatalf("rename = %d %v, want 422 rename_refused", status, got)
	}
	status, got = c.do(t, "PATCH", "test-token", base+"/triage-bot", map[string]any{"name": "triage-bot", "timeout_minutes": 90})
	if status != 200 || got["builder"].(map[string]any)["name"] != "triage-bot" || got["builder"].(map[string]any)["timeout_minutes"] != float64(90) {
		t.Fatalf("update = %d %v", status, got)
	}
	if status, _ := c.do(t, "PATCH", "test-token", base+"/triage", map[string]any{"timeout_minutes": 10}); status != 404 {
		t.Fatalf("update of a builder that doesn't exist = %d, want 404", status)
	}
	if status, got := c.do(t, "PATCH", "test-token", base+"/triage-bot", map[string]any{"kind": "buildkite"}); status != 400 {
		t.Fatalf("a kind change = %d %v", status, got)
	}
	// New settings are validated again; a secret left out stays.
	status, got = c.do(t, "PATCH", "test-token", base+"/bk", map[string]any{"settings": map[string]string{"organization": "acme", "pipeline": "api"}})
	if status != 200 {
		t.Fatalf("settings update keeping the token = %d %v", status, got)
	}
	if status, got := c.do(t, "PATCH", "test-token", base+"/triage-bot", map[string]any{"settings": map[string]string{"url": "ftp://x"}}); status != 422 {
		t.Fatalf("bad settings update = %d %v", status, got)
	}
	status, got = c.do(t, "PATCH", "test-token", base+"/triage-bot", map[string]any{"settings": map[string]string{"url": "https://ci2.example.com/hook"}})
	if status != 200 || got["builder"].(map[string]any)["remote"] != "https://ci2.example.com/hook" {
		t.Fatalf("settings update = %d %v", status, got)
	}

	if status, _ := c.do(t, "DELETE", "test-token", base+"/triage-bot", nil); status != 204 {
		t.Fatalf("delete = %d", status)
	}
	if status, _ := c.do(t, "DELETE", "test-token", base+"/triage-bot", nil); status != 404 {
		t.Fatalf("second delete = %d, want 404", status)
	}
	if rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo"); rec.CIIntegrations != 2 {
		t.Fatalf("CIIntegrations = %d, want 2", rec.CIIntegrations)
	}
}

// TestNewCredentialsClearBroken: a builder the service refused stays
// broken through a timeout change or a save of the same settings, and new
// credentials (settings that differ, or a new signing secret) clear it.
func TestNewCredentialsClearBroken(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.ciConnectors["webhook"] = webhook.CI{PublicURL: "https://gitstack.test", AllowPrivate: true, AllowLoopback: true}
	ctx := context.Background()
	const base = "/api/v1/repos/tester/demo/builders"
	if status, got := c.do(t, "POST", "test-token", base, map[string]any{"name": "hook", "kind": "webhook",
		"settings": map[string]string{"url": "https://ci.example.com/hook"}}); status != 201 {
		t.Fatalf("create = %d %v", status, got)
	}
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	in, _ := c.srv.RepoBuilder(ctx, rec, "hook")
	breakIt := func() {
		t.Helper()
		if err := c.srv.integrations.SetStatus(ctx, in.ID, integrations.StatusBroken, "the URL must use https"); err != nil {
			t.Fatal(err)
		}
	}
	status := func(want, wantDetail string) {
		t.Helper()
		got, _, err := c.srv.integrations.Get(ctx, in.ID)
		if err != nil || got.Status != want || got.StatusDetail != wantDetail {
			t.Fatalf("status = %q %q (%v), want %q %q", got.Status, got.StatusDetail, err, want, wantDetail)
		}
	}
	breakIt()
	for _, body := range []map[string]any{
		{"timeout_minutes": 30},
		{"settings": map[string]string{"url": "https://ci.example.com/hook"}},
	} {
		if code, got := c.do(t, "PATCH", "test-token", base+"/hook", body); code != 200 {
			t.Fatalf("update %v = %d %v", body, code, got)
		}
		status(integrations.StatusBroken, "the URL must use https")
	}
	if code, got := c.do(t, "PATCH", "test-token", base+"/hook", map[string]any{"settings": map[string]string{"url": "https://ci2.example.com/hook"}}); code != 200 ||
		got["builder"].(map[string]any)["status"] != integrations.StatusActive || got["builder"].(map[string]any)["status_detail"] != nil {
		t.Fatalf("new URL = %d %v, want active", code, got)
	}
	status(integrations.StatusActive, "")

	breakIt()
	actor, _ := c.srv.users.ByHandle(ctx, "tester")
	if _, err := c.srv.NewCIWebhookSecret(ctx, actor, rec, in.ID); err != nil {
		t.Fatal(err)
	}
	status(integrations.StatusActive, "")
}

func TestChecksByBuilder(t *testing.T) {
	t.Parallel()
	src := []byte(`
def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review"), check(name = "lint", by = "bk"), check("test", by = "bk")]
    for n in ["a", "b"]:
        reqs.append(check(n, by = "bk"))  # computed names are not seen
    reqs.append(check("triage", by = "triage-bot"))
    reqs.append(check("plain"))
    return reqs
`)
	got := checksByBuilder(src)
	if fmt.Sprint(got) != "map[:[plain] bk:[lint test] triage-bot:[triage]]" {
		t.Fatalf("checks by builder = %v", got)
	}
	if got := checksByBuilder([]byte("def review(r:\n")); got != nil {
		t.Fatalf("a script that does not parse = %v", got)
	}
}

func TestBuilderStatusTestAndUsedBy(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	ctx := context.Background()
	answer := 204
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GitStack-Event") != "test" {
			t.Errorf("event = %q", r.Header.Get("X-GitStack-Event"))
		}
		w.WriteHeader(answer)
	}))
	t.Cleanup(hook.Close)
	c.srv.ciConnectors["webhook"] = webhook.CI{PublicURL: "https://gitstack.test", AllowPrivate: true, AllowLoopback: true}
	const base = "/api/v1/repos/tester/demo/builders"
	status, got := c.do(t, "POST", "test-token", base, map[string]any{"name": "triage-bot", "kind": "webhook",
		"settings": map[string]string{"url": hook.URL + "/hook"}})
	if status != 201 {
		t.Fatalf("create = %d %v", status, got)
	}
	b := got["builder"].(map[string]any)
	if b["delivery"] != "no_deliveries" || b["timeout_minutes"] != float64(20) || fmt.Sprint(b["used_by"]) != "[]" {
		t.Fatalf("new webhook builder = %v", b)
	}
	c.connect(t) // a Buildkite builder, named "buildkite"

	// The test delivery answers what the URL answered.
	if status, got := c.do(t, "POST", "test-token", base+"/triage-bot/test", nil); status != 200 || got["ok"] != true || got["status"] != float64(204) {
		t.Fatalf("test = %d %v", status, got)
	}
	answer = 500
	if status, got := c.do(t, "POST", "test-token", base+"/triage-bot/test", nil); status != 200 || got["ok"] != false || got["status"] != float64(500) {
		t.Fatalf("test of a failing URL = %d %v", status, got)
	}
	if status, _ := c.do(t, "POST", "dev2-token", base+"/triage-bot/test", nil); status != 403 {
		t.Fatalf("reader test = %d, want 403", status)
	}
	if status, got := c.do(t, "POST", "test-token", base+"/buildkite/test", nil); status != 422 {
		t.Fatalf("test of a Buildkite builder = %d %v", status, got)
	}

	// A delivery that failed shows with its error and time.
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	in, _ := c.srv.RepoBuilder(ctx, rec, "triage-bot")
	r, err := c.srv.RequestChecks(ctx, rec, in.ID, connect.Target{Kind: connect.TargetBatch, SHA: testSHA, Stack: "x"}, []connect.CheckSpec{{Name: "triage"}})
	if err != nil {
		t.Fatal(err)
	}
	claimed, _, _ := c.srv.ciRequests.ClaimCheckRequest(ctx, r.ID)
	if err := c.srv.ciRequests.RetryCheckRequest(ctx, claimed, errors.New("the builder answered 500"), false); err != nil {
		t.Fatal(err)
	}

	// used_by reads the base branch's policy.star.
	bare := registeredBare(t, c.srv, "tester", "demo")
	baseSHA, _, _, _ := seedTwoCommits(t, bare)
	main := commitFile(t, bare, baseSHA, ".gitstack/policy.star",
		"def review(r):\n    return [check(\"triage\", by = \"triage-bot\", per = \"review\"), check(\"security\", by = \"triage-bot\")]\n")
	mustUpdateRef(t, bare, "refs/heads/main", main)
	status, list := c.do(t, "GET", "test-token", base, nil)
	items, _ := list["builders"].([]any)
	if status != 200 || len(items) != 2 {
		t.Fatalf("list = %d %v", status, list)
	}
	for _, it := range items {
		v := it.(map[string]any)
		switch v["name"] {
		case "triage-bot":
			if v["delivery"] != "last_delivery_failed" || v["delivery_error"] != "the builder answered 500" || v["delivery_at"] == nil ||
				fmt.Sprint(v["used_by"]) != "[security triage]" {
				t.Errorf("triage-bot = %v", v)
			}
		case "buildkite":
			if v["delivery"] != "no_deliveries" || fmt.Sprint(v["used_by"]) != "[]" {
				t.Errorf("buildkite = %v", v)
			}
		}
	}
}
