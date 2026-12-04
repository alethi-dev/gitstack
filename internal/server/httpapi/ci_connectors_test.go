package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/laneci"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

type ciTestServer struct {
	ts     *httptest.Server
	srv    *Server
	checks *checks.Store
	ints   *integrations.Store
	fake   *fakebuildkite.Fake
	db     *sql.DB
}

// newCITestServer is a server with repo tester/demo (owner tester, device
// token "test-token"), a reader dev2 ("dev2-token"), the checks and
// integrations stores, and Buildkite pointed at a stand-in with pipeline
// acme/api.
func newCITestServer(t *testing.T) ciTestServer {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewSQLiteStore(sqlDB)
	ds := devices.NewSQLiteStore(sqlDB)
	for handle, token := range map[string]string{"tester": "test-token", "dev2": "dev2-token"} {
		uid, _ := ulid.New()
		if err := us.Add(ctx, users.User{ULID: uid, Handle: handle, CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		dev, _ := ulid.New()
		if err := ds.Create(ctx, devices.Device{ULID: dev, UserULID: uid, Name: handle, TokenHash: auth.HashToken(token), CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: repocachetest.Root(t), PublicURL: "https://gitstack.test"},
		"test-token", us, registry.NewSQLiteStore(sqlDB), sessions.NewStore(nil), ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs := checks.NewStore(sqlDB)
	ints := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	srv.WithChecks(cs)
	srv.WithIntegrations(ints)
	srv.laneCI = laneci.New(sqlDB)
	fake := fakebuildkite.New(fakebuildkite.Options{Token: "bkua_test", Scopes: []string{"read_builds", "write_builds"}, Pipelines: []string{"acme/api"}})
	api := httptest.NewServer(fake.API())
	t.Cleanup(api.Close)
	srv.WithCIConnectors(connect.Registry{"buildkite": buildkite.CI{BaseURL: api.URL, Client: api.Client()}})
	mustCreateRepo(t, srv, "tester", "demo")
	dev2, _ := us.ByHandle(ctx, "dev2")
	mustAddRepoReader(t, srv, "tester", "demo", dev2.ULID)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ciTestServer{ts: ts, srv: srv, checks: cs, ints: ints, fake: fake, db: sqlDB}
}

func mustAddRepoReader(t *testing.T, srv *Server, ns, name, ulid string) {
	t.Helper()
	if err := srv.repos.(interface {
		SetGrant(ctx context.Context, ns, name, userULID string, role registry.Role, by string) error
	}).SetGrant(context.Background(), ns, name, ulid, registry.RoleRead, ""); err != nil {
		t.Fatal(err)
	}
}

func (c ciTestServer) do(t *testing.T, method, token, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.ts.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (c ciTestServer) connect(t *testing.T) map[string]any {
	t.Helper()
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/integrations", map[string]any{
		"kind": "buildkite", "settings": map[string]string{"organization": "acme", "pipeline": "api", "api_token": "bkua_test"}})
	if status != 201 {
		t.Fatalf("connect = %d %v", status, got)
	}
	return got
}

func TestCIIntegrationsAPI(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	// A reader cannot connect one.
	if status, _ := c.do(t, "POST", "dev2-token", "/api/v1/repos/tester/demo/integrations", map[string]any{"kind": "buildkite"}); status != 403 {
		t.Fatalf("reader connect = %d, want 403", status)
	}
	// The connector checks the settings with Buildkite first.
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/integrations", map[string]any{
		"kind": "buildkite", "settings": map[string]string{"organization": "acme", "pipeline": "api", "api_token": "bkua_wrong"}})
	if errObj, _ := got["error"].(map[string]any); status != 422 || errObj["details"].(map[string]any)["field"] != "api_token" {
		t.Fatalf("connect with a wrong token = %d %v", status, got)
	}
	connected := c.connect(t)
	id, _ := connected["id"].(string)
	if connected["webhook_url"] != "https://gitstack.test/hooks/buildkite/"+id || connected["webhook_secret"] == "" ||
		!strings.HasPrefix(connected["fetch_token"].(string), "gsi_") || connected["remote"] != "acme/api" {
		t.Fatalf("connected = %v", connected)
	}
	if status, _ := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/integrations", map[string]any{
		"kind": "buildkite", "settings": map[string]string{"organization": "acme", "pipeline": "api", "api_token": "bkua_test"}}); status != 409 {
		t.Fatalf("second connect = %d, want 409", status)
	}
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	if rec.CIIntegrations != 1 {
		t.Fatalf("CIIntegrations = %d", rec.CIIntegrations)
	}
	status, list := c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/integrations", nil)
	items, _ := list["integrations"].([]any)
	if status != 200 || len(items) != 1 {
		t.Fatalf("list = %d %v", status, list)
	}
	item := items[0].(map[string]any)
	if item["label"] != "Buildkite" || item["status"] != "active" {
		t.Fatalf("listed = %v", item)
	}
	if _, ok := item["webhook_secret"]; ok {
		t.Fatalf("the list hands out the signing secret: %v", item)
	}
	if b, _ := json.Marshal(item); strings.Contains(string(b), "bkua_test") {
		t.Fatal("the list shows the API token")
	}
	// A new token replaces the old, with the rights asked for.
	if status, _ := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/integrations/"+id+"/fetch_token",
		map[string]any{"scopes": []string{"branches"}}); status != 422 {
		t.Fatalf("branches scope with no patterns = %d, want 422", status)
	}
	status, tok := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/integrations/"+id+"/fetch_token",
		map[string]any{"scopes": []string{"tags", "branches"}, "branches": []string{"release/*"}})
	if status != 200 || tok["fetch_token"] == connected["fetch_token"] {
		t.Fatalf("new fetch token = %d %v", status, tok)
	}
	_, list = c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/integrations", nil)
	if item := list["integrations"].([]any)[0].(map[string]any); fmt.Sprint(item["token_scopes"]) != "[fetch tags branches]" {
		t.Fatalf("token scopes = %v", item["token_scopes"])
	}
	if _, _, ok, _ := c.ints.Resolve(context.Background(), connected["fetch_token"].(string)); ok {
		t.Fatal("the replaced fetch token still works")
	}
	if status, _ := c.do(t, "DELETE", "test-token", "/api/v1/repos/tester/demo/integrations/"+id, nil); status != 204 {
		t.Fatalf("disconnect = %d", status)
	}
	if status, _ := c.do(t, "DELETE", "test-token", "/api/v1/repos/tester/demo/integrations/"+id, nil); status != 404 {
		t.Fatalf("second disconnect = %d, want 404", status)
	}
}

func deliver(t *testing.T, c ciTestServer, path string, body []byte, header string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", c.ts.URL+path, bytes.NewReader(body))
	if header != "" {
		req.Header.Set("X-Buildkite-Signature", header)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestCIWebhookRecordsVerifiedDeliveriesOnly(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	connected := c.connect(t)
	id, secret := connected["id"].(string), connected["webhook_secret"].(string)
	hook := "/hooks/buildkite/" + id
	body := []byte(`{"event":"build.finished","build":{"number":3,"state":"passed","commit":"` + testSHA +
		`","web_url":"https://buildkite.com/acme/api/builds/3","finished_at":"2026-11-22T10:00:00.000Z","jobs":[],"meta_data":{"gitstack_integration":"` + id + `"}},"pipeline":{"slug":"api"}}`)
	now := time.Now()
	for _, tc := range []struct {
		name, path, header string
		want               int
	}{
		{"no signature", hook, "", 401},
		{"another secret", hook, buildkite.Sign(body, "not-the-secret", now), 401},
		{"stale", hook, buildkite.Sign(body, secret, now.Add(-10*time.Minute)), 401},
		{"unknown integration", "/hooks/buildkite/01NOSUCH", buildkite.Sign(body, secret, now), 404},
		{"wrong kind for the integration", "/hooks/circleci/" + id, buildkite.Sign(body, secret, now), 404},
	} {
		if got := deliver(t, c, tc.path, body, tc.header); got != tc.want {
			t.Errorf("%s: delivery = %d, want %d", tc.name, got, tc.want)
		}
	}
	if got, _ := c.checks.ChecksForCommits(context.Background(), "tester", "demo", []string{testSHA}); len(got[testSHA]) != 0 {
		t.Fatalf("a refused delivery recorded %+v", got)
	}
	if got := deliver(t, c, hook, body, buildkite.Sign(body, secret, now)); got != 200 {
		t.Fatalf("signed delivery = %d", got)
	}
	got, _ := c.checks.ChecksForCommits(context.Background(), "tester", "demo", []string{testSHA})
	if rows := got[testSHA]; len(rows) != 1 || rows[0].Integration != id || rows[0].Kind != "buildkite" || rows[0].CheckName != "api" ||
		rows[0].Outcome != checks.OutcomePass || rows[0].ExternalID != "3" {
		t.Fatalf("recorded = %+v", got[testSHA])
	}
	in, _, _ := c.ints.Get(context.Background(), id)
	if in.LastEventAt == "" {
		t.Fatal("the delivery was not noted on the integration")
	}
}

// A delivery signed with a secret whose maker no longer administers the
// repo is refused, verified or not, until an admin makes a new secret.
func TestCIWebhookRefusedWhenSecretMakerLostAdmin(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	ctx := context.Background()
	dev2, _ := c.srv.users.ByHandle(ctx, "dev2")
	grant := func(role registry.Role) {
		t.Helper()
		if err := c.srv.repos.(interface {
			SetGrant(ctx context.Context, ns, name, userULID string, role registry.Role, by string) error
		}).SetGrant(ctx, "tester", "demo", dev2.ULID, role, ""); err != nil {
			t.Fatal(err)
		}
	}
	grant(registry.RoleOwner)
	status, connected := c.do(t, "POST", "dev2-token", "/api/v1/repos/tester/demo/integrations", map[string]any{
		"kind": "buildkite", "settings": map[string]string{"organization": "acme", "pipeline": "api", "api_token": "bkua_test"}})
	if status != 201 {
		t.Fatalf("connect as dev2 = %d %v", status, connected)
	}
	id, secret := connected["id"].(string), connected["webhook_secret"].(string)
	hook := "/hooks/buildkite/" + id
	delivery := func(sha string) []byte {
		return []byte(`{"event":"build.finished","build":{"number":3,"state":"passed","commit":"` + sha +
			`","web_url":"https://buildkite.com/acme/api/builds/3","finished_at":"2026-11-22T10:00:00.000Z","jobs":[],"meta_data":{"gitstack_integration":"` + id + `"}},"pipeline":{"slug":"api"}}`)
	}
	first, second := testSHA, strings.Repeat("cd", 20)
	if got := deliver(t, c, hook, delivery(first), buildkite.Sign(delivery(first), secret, time.Now())); got != 200 {
		t.Fatalf("delivery while its maker administers the repo = %d, want 200", got)
	}
	grant(registry.RoleWrite)
	if got := deliver(t, c, hook, delivery(second), buildkite.Sign(delivery(second), secret, time.Now())); got != http.StatusForbidden {
		t.Fatalf("delivery after its maker was demoted = %d, want 403", got)
	}
	if got, _ := c.checks.ChecksForCommits(ctx, "tester", "demo", []string{second}); len(got[second]) != 0 {
		t.Fatalf("a refused delivery recorded %+v", got[second])
	}
	// The repo's owner makes a new secret, and deliveries count again.
	status, made := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/integrations/"+id+"/webhook_secret", nil)
	fresh, _ := made["webhook_secret"].(string)
	if status != 200 || fresh == "" {
		t.Fatalf("new secret = %d %v", status, made)
	}
	if got := deliver(t, c, hook, delivery(second), buildkite.Sign(delivery(second), fresh, time.Now())); got != 200 {
		t.Fatalf("delivery with the owner's new secret = %d, want 200", got)
	}
}

func TestMarkConnectorChecks(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	connected := c.connect(t)
	id := connected["id"].(string)
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	member, _ := c.srv.users.ByHandle(context.Background(), "tester")
	plan := func(branch, origin string) *landing.Plan {
		return &landing.Plan{Landing: []*store.Review{{ReviewID: "R1", BranchName: branch, Origin: origin,
			Patchsets: []store.Patchset{{TipSHA: testSHA}}}}}
	}
	refusal := func(names ...string) *landing.LandErr {
		return &landing.LandErr{Code: "checks_missing", Details: map[string]any{"review_id": "R1", "checks": names}}
	}
	for _, tc := range []struct {
		name     string
		lander   *users.User
		plan     *landing.Plan
		checks   []string
		marked   bool
		coverAll bool
	}{
		{"member's land, pinned name", member, plan("feat", ""), []string{"buildkite:api"}, true, true},
		{"unqualified name", member, plan("feat", ""), []string{"api"}, true, true},
		{"github-pinned name is not Buildkite's", member, plan("feat", ""), []string{"github:api"}, false, false},
		{"another check too", member, plan("feat", ""), []string{"api", "lint"}, true, false},
		{"automerge of a member's stack", nil, plan("feat", ""), []string{"api"}, true, true},
		{"automerge of a pull request", nil, plan("gh-pr/3", "github-pr"), []string{"api"}, false, false},
		{"automerge of a lane", nil, plan("@01ARZ3NDEKTSV4RRFFQ69G5FAV/fix", ""), []string{"api"}, false, false},
		{"a member lands a pull request", member, plan("gh-pr/3", "github-pr"), []string{"api"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lerr := refusal(tc.checks...)
			covered := c.srv.markConnectorChecks(context.Background(), rec, tc.lander, tc.plan, lerr)
			ids := stringsDetail(lerr.Details["ci_request"])
			if marked := len(ids) == 1 && ids[0] == id && lerr.Details["tip_sha"] == testSHA; marked != tc.marked || covered != tc.coverAll {
				t.Fatalf("marked=%v covered=%v (details %v), want marked=%v covered=%v", marked, covered, lerr.Details, tc.marked, tc.coverAll)
			}
		})
	}
	// A broken integration is named, never asked.
	if err := c.ints.SetStatus(context.Background(), id, integrations.StatusBroken, "Buildkite refused the API token."); err != nil {
		t.Fatal(err)
	}
	lerr := refusal("buildkite:api")
	c.srv.markConnectorChecks(context.Background(), rec, member, plan("feat", ""), lerr)
	if lerr.Details["ci_request"] != nil || !strings.Contains(lerr.Details["required_action"].(string), "Buildkite acme/api") {
		t.Fatalf("broken integration's refusal = %v", lerr.Details)
	}
}

func TestRequestConnectorChecksStartsOnce(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	connected := c.connect(t)
	id := connected["id"].(string)
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	stackErr := func() error {
		return &gitserver.StackError{Code: "checks_missing", Details: map[string]any{
			"review_id": "R1", "checks": []string{"buildkite:api"}, "ci_request": []string{id}, "tip_sha": testSHA}}
	}
	for i, want := range []bool{false, true} {
		lerr := c.srv.requestConnectorChecks(context.Background(), rec, stackErr())
		if lerr == nil || lerr.Code != "checks_started" {
			t.Fatalf("request %d = %+v", i, lerr)
		}
		builds := lerr.Details["builds"].([]ciBuild)
		if len(builds) != 1 || builds[0].Existing != want || builds[0].Name != "api" {
			t.Fatalf("request %d builds = %+v", i, builds)
		}
	}
	if n := len(c.fake.Builds()); n != 1 {
		t.Fatalf("builds created = %d, want 1", n)
	}
	got, _ := c.checks.ChecksForCommits(context.Background(), "tester", "demo", []string{testSHA})
	if rows := got[testSHA]; len(rows) != 1 || rows[0].Outcome != checks.OutcomeRunning {
		t.Fatalf("check after the request = %+v, want running", rows)
	}
	// A revoked token breaks the integration.
	in, _, _ := c.ints.Get(context.Background(), id)
	in.Secrets[buildkite.SecretAPIToken] = "bkua_revoked"
	if err := c.ints.SetSecrets(context.Background(), id, in.Secrets, ""); err != nil {
		t.Fatal(err)
	}
	if lerr := c.srv.requestConnectorChecks(context.Background(), rec, stackErr()); lerr == nil || lerr.Code != "checks_dispatch_failed" {
		t.Fatalf("request with a revoked token = %+v", lerr)
	}
	if in, _, _ := c.ints.Get(context.Background(), id); in.Status != integrations.StatusBroken {
		t.Fatalf("status = %q, want broken", in.Status)
	}
}

func TestCIPollRecoversALostDelivery(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	connected := c.connect(t)
	id := connected["id"].(string)
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	c.srv.requestConnectorChecks(context.Background(), rec, &gitserver.StackError{Code: "checks_missing", Details: map[string]any{
		"review_id": "R1", "checks": []string{"api"}, "ci_request": []string{id}, "tip_sha": testSHA}})
	if err := c.fake.SetState(context.Background(), "acme", "api", 1, "failed"); err != nil {
		t.Fatal(err)
	}
	c.srv.pollCIRuns(context.Background(), time.Now().Add(time.Hour))
	got, _ := c.checks.ChecksForCommits(context.Background(), "tester", "demo", []string{testSHA})
	if rows := got[testSHA]; len(rows) != 1 || rows[0].Outcome != checks.OutcomeFail {
		t.Fatalf("check after the poll = %+v, want failed", rows)
	}
}

// A poll that finds the integration's token revoked marks it broken and
// stops there, instead of polling every other running build with the same
// refused token.
func TestCIPollStopsOnRevokedToken(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	connected := c.connect(t)
	id := connected["id"].(string)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	for i, tip := range []string{testSHA, strings.Repeat("ab", 20)} {
		lerr := c.srv.requestConnectorChecks(ctx, rec, &gitserver.StackError{Code: "checks_missing", Details: map[string]any{
			"review_id": fmt.Sprintf("R%d", i+1), "checks": []string{"api"}, "ci_request": []string{id}, "tip_sha": tip}})
		if lerr == nil || lerr.Code != "checks_started" {
			t.Fatalf("request %d = %+v", i, lerr)
		}
	}
	if n := len(c.fake.Builds()); n != 2 {
		t.Fatalf("builds created = %d, want 2", n)
	}
	in, _, _ := c.ints.Get(ctx, id)
	in.Secrets[buildkite.SecretAPIToken] = "bkua_revoked"
	if err := c.ints.SetSecrets(ctx, id, in.Secrets, ""); err != nil {
		t.Fatal(err)
	}
	before := len(c.fake.Calls())
	c.srv.pollCIRuns(ctx, time.Now().Add(time.Hour))
	var polls []string
	for _, call := range c.fake.Calls()[before:] {
		if strings.HasPrefix(call, "GET ") && strings.Contains(call, "/builds/") {
			polls = append(polls, call)
		}
	}
	if len(polls) != 1 {
		t.Fatalf("polls with a revoked token = %q, want exactly one", polls)
	}
	if in, _, _ := c.ints.Get(ctx, id); in.Status != integrations.StatusBroken {
		t.Fatalf("status = %q, want broken", in.Status)
	}
}

// An integration's label, which readers see as a CI comment's author and
// writers in land refusals, names a webhook by its host alone: its URL's
// path and query may carry a secret.
func TestIntegrationLabelHidesTheWebhookURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ci   connect.CI
		in   integrations.Integration
		want string
	}{
		{webhook.CI{}, integrations.Integration{Kind: "webhook", RemoteID: "https://ci.example.com/gitstack/T0K3N?key=s3cret"}, "Webhook ci.example.com"},
		{webhook.CI{}, integrations.Integration{Kind: "webhook"}, "Webhook"},
		{buildkite.CI{}, integrations.Integration{Kind: "buildkite", RemoteID: "acme/api"}, "Buildkite acme/api"},
	} {
		if got := integrationLabel(tc.ci, tc.in); got != tc.want {
			t.Errorf("integrationLabel(%s %q) = %q, want %q", tc.in.Kind, tc.in.RemoteID, got, tc.want)
		}
	}
}
