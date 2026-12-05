package buildkite_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const (
	token  = "bkua_test"
	secret = "whsec_test"
	sha    = "0123456789abcdef0123456789abcdef01234567"
)

func newFake(t *testing.T, scopes ...string) (*fakebuildkite.Fake, buildkite.CI) {
	t.Helper()
	if scopes == nil {
		scopes = []string{"read_builds", "write_builds"}
	}
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: scopes, Pipelines: []string{"acme/api"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	return fake, buildkite.CI{BaseURL: ts.URL, Client: ts.Client()}
}

func integration() connect.Integration {
	return connect.Integration{
		ID: "01INTEGRATION", Kind: "buildkite", Repo: registry.Repo{Namespace: "acme", Name: "site"},
		Settings: map[string]string{buildkite.SettingOrganization: "acme", buildkite.SettingPipeline: "api"},
		Secrets:  map[string]string{buildkite.SecretAPIToken: token, connect.WebhookSecret: secret},
	}
}

func TestOutcome(t *testing.T) {
	for _, tc := range []struct {
		state   string
		blocked bool
		want    checks.Outcome
	}{
		{"creating", false, checks.OutcomeRunning},
		{"scheduled", false, checks.OutcomeRunning},
		{"running", false, checks.OutcomeRunning},
		{"waiting", false, checks.OutcomeRunning},
		{"failing", false, checks.OutcomeRunning},
		{"blocked", false, checks.OutcomeRunning},
		{"passed", true, checks.OutcomeRunning},
		{"passed", false, checks.OutcomePass},
		{"failed", false, checks.OutcomeFail},
		{"failed", true, checks.OutcomeFail},
		{"canceled", false, checks.OutcomeCancelled},
		{"canceling", false, checks.OutcomeCancelled},
		{"not_run", false, checks.OutcomeFail},
		{"waiting_failed", false, checks.OutcomeFail},
		{"skipped", false, checks.OutcomeCancelled},
		{"some_new_state", false, checks.OutcomeRunning},
	} {
		if got := buildkite.Outcome(tc.state, tc.blocked); got != tc.want {
			t.Errorf("Outcome(%q, blocked=%t) = %q, want %q", tc.state, tc.blocked, got, tc.want)
		}
	}
}

func TestValidate(t *testing.T) {
	ctx := context.Background()
	_, ci := newFake(t)
	got, err := ci.Validate(ctx, map[string]string{"organization": " ACME ", "pipeline": "api"}, map[string]string{"api_token": token})
	if err != nil {
		t.Fatal(err)
	}
	if got.RemoteID != "acme/api" || got.Settings["organization"] != "acme" {
		t.Fatalf("Validated = %+v", got)
	}
	for _, tc := range []struct {
		name            string
		org, pipe, tok  string
		field, contains string
	}{
		{"bad org slug", "acme inc", "api", token, "organization", "organization slug"},
		{"bad pipeline slug", "acme", "", token, "pipeline", "pipeline slug"},
		{"no token", "acme", "api", "", "api_token", "API token"},
		{"wrong token", "acme", "api", "bkua_other", "api_token", "refused"},
		{"unknown pipeline", "acme", "web", token, "pipeline", "no such pipeline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ci.Validate(ctx, map[string]string{"organization": tc.org, "pipeline": tc.pipe}, map[string]string{"api_token": tc.tok})
			var ce *connect.Error
			if !errors.As(err, &ce) || ce.Field != tc.field || !strings.Contains(ce.Message, tc.contains) {
				t.Fatalf("Validate = %v (%+v), want a %s error containing %q", err, ce, tc.field, tc.contains)
			}
		})
	}
	_, readOnly := newFake(t, "read_builds")
	_, err = readOnly.Validate(ctx, map[string]string{"organization": "acme", "pipeline": "api"}, map[string]string{"api_token": token})
	if err == nil || !strings.Contains(err.Error(), "write_builds") {
		t.Fatalf("Validate with read_builds only = %v, want the missing scope named", err)
	}
}

func TestRequestCreatesOnceThenFindsIt(t *testing.T) {
	ctx := context.Background()
	fake, ci := newFake(t)
	in := integration()
	tip := connect.Tip{SHA: sha, Branch: "feat", ReviewID: "R7", Title: "api: rate limits", AuthorName: "Ada", AuthorEmail: "ada@example.com", Stack: "feat"}
	run, err := ci.Request(ctx, in, tip)
	if err != nil {
		t.Fatal(err)
	}
	if run.Existing || run.ExternalID != "1" || run.CheckName != "api" || run.Outcome != checks.OutcomeRunning || run.CommitSHA != sha {
		t.Fatalf("first Request = %+v", run)
	}
	builds := fake.Builds()
	if len(builds) != 1 {
		t.Fatalf("builds = %+v", builds)
	}
	b := builds[0]
	if b.Commit != sha || b.Branch != "feat" || b.Message != "api: rate limits (R7)" || !b.IgnoreBranchFilters ||
		b.Env["GITSTACK_REPO"] != "acme/site" || b.Env["GITSTACK_REVIEW"] != "R7" || b.Env["GITSTACK_STACK"] != "feat" ||
		b.MetaData[buildkite.MetaIntegration] != in.ID || b.Author["email"] != "ada@example.com" {
		t.Fatalf("created build = %+v", b)
	}
	for k, v := range b.Env {
		if strings.Contains(v, token) || strings.Contains(v, secret) {
			t.Fatalf("a secret is in the build env (%s)", k)
		}
	}
	again, err := ci.Request(ctx, in, tip)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Existing || again.ExternalID != "1" || len(fake.Builds()) != 1 {
		t.Fatalf("second Request = %+v, builds %d; want the existing build", again, len(fake.Builds()))
	}
	// Another integration on the same pipeline does not reuse this one's.
	other := integration()
	other.ID = "01OTHER"
	if r, err := ci.Request(ctx, other, tip); err != nil || r.Existing {
		t.Fatalf("other integration's Request = %+v, %v; want a new build", r, err)
	}
	// A skipped build tested nothing, so the next request builds again.
	if err := fake.SetState(ctx, "acme", "api", 1, "skipped"); err != nil {
		t.Fatal(err)
	}
	if r, err := ci.Request(ctx, in, tip); err != nil || r.Existing || r.ExternalID != "3" {
		t.Fatalf("Request after a skip = %+v, %v; want build 3", r, err)
	}
}

func TestRequestRevokedTokenBreaks(t *testing.T) {
	_, ci := newFake(t)
	in := integration()
	in.Secrets[buildkite.SecretAPIToken] = "bkua_revoked"
	_, err := ci.Request(context.Background(), in, connect.Tip{SHA: sha, Branch: "feat"})
	var ce *connect.Error
	if !errors.As(err, &ce) || !ce.Broken {
		t.Fatalf("Request with a revoked token = %v, want a broken refusal", err)
	}
}

func TestPollReadsTheBuild(t *testing.T) {
	ctx := context.Background()
	fake, ci := newFake(t)
	in := integration()
	run, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.SetState(ctx, "acme", "api", 1, "passed"); err != nil {
		t.Fatal(err)
	}
	ups, err := ci.Poll(ctx, in, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(ups) != 1 || ups[0].Outcome != checks.OutcomePass || ups[0].CommitSHA != sha || ups[0].CheckName != "api" || ups[0].UpdatedAt == "" {
		t.Fatalf("Poll = %+v", ups)
	}
}

func deliveryBody(event, pipeline, commit, state string) []byte {
	return []byte(`{"event":"` + event + `","build":{"id":"b","number":4,"state":"` + state + `","commit":"` + commit +
		`","web_url":"https://buildkite.com/acme/api/builds/4","started_at":"2026-11-22T10:00:00.000Z","finished_at":"2026-11-22T10:05:00.000Z","jobs":[],"meta_data":{"gitstack_integration":"01INTEGRATION"},"pipeline":{"slug":"` + pipeline + `"}},"pipeline":{"slug":"` + pipeline + `"}}`)
}

func delivery(body []byte, header string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/hooks/buildkite/01INTEGRATION", bytes.NewReader(body))
	if header != "" {
		r.Header.Set("X-Buildkite-Signature", header)
	}
	return r
}

func TestWebhook(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 10, 6, 0, 0, time.UTC)
	ci := buildkite.CI{Now: func() time.Time { return now }}
	in := integration()
	body := deliveryBody("build.finished", "api", sha, "failed")

	ups, err := ci.Webhook(ctx, in, delivery(body, buildkite.Sign(body, secret, now)))
	if err != nil {
		t.Fatal(err)
	}
	if len(ups) != 1 || ups[0] != (connect.CheckUpdate{CommitSHA: sha, CheckName: "api", Outcome: checks.OutcomeFail,
		URL: "https://buildkite.com/acme/api/builds/4", ExternalID: "4", StartedAt: "2026-11-22T10:00:00.000Z",
		CompletedAt: "2026-11-22T10:05:00.000Z", UpdatedAt: "2026-11-22T10:05:00.000000000Z"}) {
		t.Fatalf("updates = %+v", ups)
	}

	for _, tc := range []struct {
		name   string
		header string
	}{
		{"no signature", ""},
		{"bad signature", "timestamp=" + "1795341960" + ",signature=00ff"},
		{"another integration's secret", buildkite.Sign(body, "whsec_other", now)},
		{"stale timestamp", buildkite.Sign(body, secret, now.Add(-6*time.Minute))},
		{"future timestamp", buildkite.Sign(body, secret, now.Add(6*time.Minute))},
		{"signature over another body", buildkite.Sign(deliveryBody("build.finished", "api", sha, "passed"), secret, now)},
		{"garbled header", "signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ci.Webhook(ctx, in, delivery(body, tc.header)); !errors.Is(err, connect.ErrSignature) {
				t.Fatalf("Webhook = %v, want ErrSignature", err)
			}
		})
	}
	t.Run("token mode is refused", func(t *testing.T) {
		r := delivery(body, "")
		r.Header.Set("X-Buildkite-Token", secret)
		if _, err := ci.Webhook(ctx, in, r); !errors.Is(err, connect.ErrSignature) {
			t.Fatalf("Webhook = %v, want ErrSignature", err)
		}
	})
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"ping", []byte(`{"event":"ping","service":{"id":"x"}}`)},
		{"job event", []byte(`{"event":"job.finished","job":{}}`)},
		{"another pipeline", deliveryBody("build.finished", "web", sha, "passed")},
		{"no commit id", deliveryBody("build.finished", "api", "HEAD", "passed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ups, err := ci.Webhook(ctx, in, delivery(tc.body, buildkite.Sign(tc.body, secret, now)))
			if err != nil || len(ups) != 0 {
				t.Fatalf("Webhook = %+v, %v; want no update", ups, err)
			}
		})
	}
}

func TestFakeDeliversSignedWebhooks(t *testing.T) {
	ctx := context.Background()
	in := integration()
	var mu sync.Mutex
	var got []connect.CheckUpdate
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ups, err := buildkite.CI{}.Webhook(r.Context(), in, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		mu.Lock()
		got = append(got, ups...)
		mu.Unlock()
	}))
	t.Cleanup(hook.Close)
	fake, ci := newFake(t)
	fake.SetWebhook(hook.URL, secret)
	if _, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "feat"}); err != nil {
		t.Fatal(err)
	}
	if err := fake.SetState(ctx, "acme", "api", 1, "passed"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	passed := false
	for _, u := range got {
		passed = passed || u.Outcome == checks.OutcomePass
	}
	if !passed || fake.LastDeliveryErr() != nil {
		t.Fatalf("delivered updates = %+v (last error %v), want the pass", got, fake.LastDeliveryErr())
	}
}

func TestRerunRetriesFailedJobsThenRebuilds(t *testing.T) {
	ctx := context.Background()
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: []string{"read_builds", "write_builds"},
		Pipelines: []string{"acme/api"}, Steps: []string{"lint", "test"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	ci := buildkite.CI{BaseURL: ts.URL, Client: ts.Client()}
	in := integration()
	run, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.SetState(ctx, "acme", "api", 1, "failed"); err != nil {
		t.Fatal(err)
	}
	// Failed only: both failed jobs are retried in build 1.
	got, err := ci.Rerun(ctx, in, run, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExternalID != "1" || got.Outcome != checks.OutcomeRunning {
		t.Fatalf("Rerun = %+v; want build 1 running again", got)
	}
	retries := 0
	for _, c := range fake.Calls() {
		if strings.Contains(c, "/retry") {
			retries++
		}
	}
	if retries != 2 || len(fake.Builds()) != 1 {
		t.Fatalf("retries = %d, builds = %d; want 2 retries in the one build", retries, len(fake.Builds()))
	}
	// A step's check retries only that step's job.
	if err := fake.SetState(ctx, "acme", "api", 1, "failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := ci.Rerun(ctx, in, connect.Run{ExternalID: "1", CheckName: "api/lint", CommitSHA: sha}, true); err != nil {
		t.Fatal(err)
	}
	retries = 0
	for _, c := range fake.Calls() {
		if strings.Contains(c, "/retry") {
			retries++
		}
	}
	if retries != 3 {
		t.Fatalf("retries = %d; want one more, for lint only", retries)
	}
	// A build still going is not run again.
	if got, err := ci.Rerun(ctx, in, run, false); err != nil || got.ExternalID != "1" || len(fake.Builds()) != 1 {
		t.Fatalf("Rerun of a running build = %+v, %v (%d builds)", got, err, len(fake.Builds()))
	}
	// Everything: a rebuild, a new build of the same commit.
	if err := fake.SetState(ctx, "acme", "api", 1, "failed"); err != nil {
		t.Fatal(err)
	}
	got, err = ci.Rerun(ctx, in, run, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExternalID != "2" || got.CommitSHA != sha || len(fake.Builds()) != 2 {
		t.Fatalf("rebuild = %+v (%d builds); want build 2 of the same commit", got, len(fake.Builds()))
	}
}

func TestStepChecks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 10, 6, 0, 0, time.UTC)
	ci := buildkite.CI{Now: func() time.Time { return now }}
	in := integration()
	build := `"build":{"id":"b","number":4,"state":"running","commit":"` + sha + `","web_url":"https://buildkite.com/acme/api/builds/4","created_at":"2026-11-22T10:00:00.000Z","meta_data":{"gitstack_integration":"01INTEGRATION"},"pipeline":{"slug":"api"}},"pipeline":{"slug":"api"}`
	job := func(key, state string, soft bool) []byte {
		s := "false"
		if soft {
			s = "true"
		}
		return []byte(`{"event":"job.finished","job":{"id":"j-` + key + `","type":"script","step_key":"` + key + `","state":"` + state +
			`","soft_failed":` + s + `,"web_url":"https://buildkite.com/acme/api/builds/4#j","started_at":"2026-11-22T10:01:00.000Z","finished_at":"2026-11-22T10:02:00.000Z"},` + build + `}`)
	}
	for _, tt := range []struct {
		key, state string
		soft       bool
		want       checks.Outcome
	}{
		{"lint", "failed", false, checks.OutcomeFail},
		{"lint", "failed", true, checks.OutcomeSkipped},
		{"test", "passed", false, checks.OutcomePass},
		{"test", "timed_out", false, checks.OutcomeFail},
		{"test", "broken", false, checks.OutcomeCancelled},
	} {
		body := job(tt.key, tt.state, tt.soft)
		ups, err := ci.Webhook(ctx, in, delivery(body, buildkite.Sign(body, secret, now)))
		if err != nil {
			t.Fatal(err)
		}
		if len(ups) != 1 || ups[0].CheckName != "api/"+tt.key || ups[0].Outcome != tt.want || ups[0].ExternalID != "4" ||
			ups[0].UpdatedAt != "2026-11-22T10:02:00.000000000Z" {
			t.Fatalf("%s %s: %+v", tt.key, tt.state, ups)
		}
	}
	// A job without a key reports nothing of its own.
	body := job("", "failed", false)
	if ups, err := ci.Webhook(ctx, in, delivery(body, buildkite.Sign(body, secret, now))); err != nil || len(ups) != 0 {
		t.Fatalf("an unkeyed job = %+v, %v", ups, err)
	}

	// The poll reads the build and its keyed steps, a retry in place of
	// the job it retried.
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: []string{"read_builds", "write_builds"},
		Pipelines: []string{"acme/api"}, Steps: []string{"lint", "test"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	pci := buildkite.CI{BaseURL: ts.URL, Client: ts.Client()}
	run, err := pci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.SetJobState(ctx, "acme", "api", 1, "lint", "failed"); err != nil {
		t.Fatal(err)
	}
	poll := func() map[string]checks.Outcome {
		t.Helper()
		ups, err := pci.Poll(ctx, in, run)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]checks.Outcome{}
		for _, u := range ups {
			got[u.CheckName] = u.Outcome
		}
		return got
	}
	if got := poll(); len(got) != 3 || got["api"] != checks.OutcomeRunning || got["api/lint"] != checks.OutcomeFail || got["api/test"] != checks.OutcomeRunning {
		t.Fatalf("Poll = %+v", got)
	}
	// test passes, so the build finishes failed; retrying lint's check
	// retries lint only.
	if err := fake.SetJobState(ctx, "acme", "api", 1, "test", "passed"); err != nil {
		t.Fatal(err)
	}
	if got := poll(); got["api"] != checks.OutcomeFail || got["api/test"] != checks.OutcomePass {
		t.Fatalf("Poll after test passed = %+v", got)
	}
	if _, err := pci.Rerun(ctx, in, connect.Run{ExternalID: "1", CheckName: "api/lint", CommitSHA: sha}, true); err != nil {
		t.Fatal(err)
	}
	if got := poll(); got["api/lint"] != checks.OutcomeRunning || got["api/test"] != checks.OutcomePass || len(got) != 3 {
		t.Fatalf("Poll after the retry = %+v", got)
	}
}

// A finished build whose delivery lists no jobs is read from the API, so
// its keyed steps report without job events.
func TestWebhookReadsTheJobsItLeftOut(t *testing.T) {
	ctx := context.Background()
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: []string{"read_builds", "write_builds"},
		Pipelines: []string{"acme/api"}, Steps: []string{"lint"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	now := time.Now()
	ci := buildkite.CI{BaseURL: ts.URL, Client: ts.Client(), Now: func() time.Time { return now }}
	in := integration()
	if _, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := fake.SetState(ctx, "acme", "api", 1, "passed"); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"event":"build.finished","build":{"id":"b","number":1,"state":"passed","commit":"` + sha +
		`","pipeline":{"slug":"api"}},"pipeline":{"slug":"api"}}`)
	ups, err := ci.Webhook(ctx, in, delivery(body, buildkite.Sign(body, secret, now)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]checks.Outcome{}
	for _, u := range ups {
		got[u.CheckName] = u.Outcome
	}
	if len(got) != 2 || got["api"] != checks.OutcomePass || got["api/lint"] != checks.OutcomePass {
		t.Fatalf("updates = %+v", got)
	}
}

// Only builds GitStack started report: a scheduled or hand-started build
// of the pipeline carries none of the integration's meta-data.
func TestOnlyOwnBuildsReport(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, 10, 6, 0, 0, time.UTC)
	ci := buildkite.CI{BaseURL: "http://127.0.0.1:1", Now: func() time.Time { return now }}
	in := integration()
	for _, meta := range []string{`{}`, `{"gitstack_integration":"01OTHER"}`} {
		body := []byte(`{"event":"build.finished","build":{"id":"b","number":4,"state":"failed","commit":"` + sha +
			`","jobs":[],"meta_data":` + meta + `,"pipeline":{"slug":"api"}},"pipeline":{"slug":"api"}}`)
		ups, err := ci.Webhook(ctx, in, delivery(body, buildkite.Sign(body, secret, now)))
		if err != nil || len(ups) != 0 {
			t.Fatalf("a build with meta_data %s = %+v, %v; want nothing", meta, ups, err)
		}
	}
	// The poll reads the build, and drops one GitStack did not start.
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: []string{"read_builds", "write_builds"}, Pipelines: []string{"acme/api"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	pci := buildkite.CI{BaseURL: ts.URL, Client: ts.Client()}
	other := in
	other.ID = "01OTHER"
	run, err := pci.Request(ctx, other, connect.Tip{SHA: sha, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if ups, err := pci.Poll(ctx, in, run); err != nil || len(ups) != 0 {
		t.Fatalf("polling another integration's build = %+v, %v", ups, err)
	}
	if ups, err := pci.Poll(ctx, other, run); err != nil || len(ups) == 0 {
		t.Fatalf("polling its own build = %+v, %v", ups, err)
	}
}

// Cancel stops a build GitStack started that still runs, reads it as no
// result, and leaves finished builds and other integrations' builds be;
// a canceled build is no build, so the next request builds again.
func TestCancel(t *testing.T) {
	ctx := context.Background()
	fake, ci := newFake(t)
	in := integration()
	run, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ci.Cancel(ctx, in, run)
	if err != nil || got.ExternalID != "1" || got.Outcome != checks.OutcomeCancelled || got.CheckName != "api" {
		t.Fatalf("Cancel = %+v, %v; want build 1 no result", got, err)
	}
	if b := fake.Builds()[0]; b.State != "canceled" {
		t.Fatalf("build state = %q, want canceled", b.State)
	}
	if _, err := ci.Cancel(ctx, in, run); !errors.Is(err, connect.ErrNotRunning) {
		t.Fatalf("cancelling a finished build = %v, want ErrNotRunning", err)
	}
	again, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main"})
	if err != nil || again.Existing || again.ExternalID != "2" {
		t.Fatalf("request after the cancel = %+v, %v; want a new build 2", again, err)
	}
	other := in
	other.ID = "01OTHER"
	var ce *connect.Error
	if _, err := ci.Cancel(ctx, other, again); !errors.As(err, &ce) {
		t.Fatalf("cancelling another integration's build = %v, want a refusal", err)
	}
	if b := fake.Builds()[1]; b.State == "canceled" {
		t.Fatal("another integration's cancel stopped the build")
	}
}

// A failed job counts as setup only when it exited with SetupExitCode (or
// never ran): per step, and for the build's check only when every failed
// step did. A retry is judged by its own exit.
func TestFailedInSetup(t *testing.T) {
	ctx := context.Background()
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: []string{"read_builds", "write_builds"},
		Pipelines: []string{"acme/api"}, Steps: []string{"lint", "test"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	ci := buildkite.CI{BaseURL: ts.URL, Client: ts.Client()}
	in := integration()
	if _, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	setup, one := buildkite.SetupExitCode, 1
	if err := fake.SetJobExit(ctx, "acme", "api", 1, "lint", "failed", &setup); err != nil {
		t.Fatal(err)
	}
	if err := fake.SetJobExit(ctx, "acme", "api", 1, "test", "failed", &one); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		check string
		want  bool
	}{{"api/lint", true}, {"api/test", false}, {"api", false}} {
		got, err := ci.FailedInSetup(ctx, in, connect.Run{ExternalID: "1", CheckName: tc.check})
		if err != nil || got != tc.want {
			t.Errorf("FailedInSetup(%s) = %t, %v; want %t", tc.check, got, err, tc.want)
		}
	}
	// test's retry fails in setup too: now the whole build did.
	if _, err := ci.Rerun(ctx, in, connect.Run{ExternalID: "1", CheckName: "api/test", CommitSHA: sha}, true); err != nil {
		t.Fatal(err)
	}
	if err := fake.SetJobExit(ctx, "acme", "api", 1, "test", "failed", &setup); err != nil {
		t.Fatal(err)
	}
	if got, err := ci.FailedInSetup(ctx, in, connect.Run{ExternalID: "1", CheckName: "api"}); err != nil || !got {
		t.Fatalf("FailedInSetup(api) after test's retry = %t, %v; want true", got, err)
	}
	other := in
	other.ID = "01OTHER"
	var ce *connect.Error
	if _, err := ci.FailedInSetup(ctx, other, connect.Run{ExternalID: "1", CheckName: "api"}); !errors.As(err, &ce) {
		t.Fatalf("another integration's build = %v, want a refusal", err)
	}
}

// A check request builds once, carries the request in its environment and
// meta-data, and every result of the build names it, each step's check
// answering the listed check its key is; the cancel stops that build.
func TestRequestChecks(t *testing.T) {
	ctx := context.Background()
	fake := fakebuildkite.New(fakebuildkite.Options{Token: token, Scopes: []string{"read_builds", "write_builds"},
		Pipelines: []string{"acme/api"}, Steps: []string{"lint", "test"}})
	ts := httptest.NewServer(fake.API())
	t.Cleanup(ts.Close)
	ci := buildkite.CI{BaseURL: ts.URL, Client: ts.Client()}
	in := integration()
	req := connect.CheckRequest{ID: "01REQUEST", Delivery: "01DELIVERY", Branch: "dana/tagline",
		Target: connect.Target{Kind: connect.TargetReview, Review: "R12", Base: strings.Repeat("a", 40), SHA: sha, Stack: "dana/tagline"},
		Checks: []connect.CheckSpec{{Name: "lint"}, {Name: "test"}}}
	run, err := ci.RequestChecks(ctx, in, req)
	if err != nil || run.Existing || run.ExternalID != "1" {
		t.Fatalf("RequestChecks = %+v, %v", run, err)
	}
	if again, err := ci.RequestChecks(ctx, in, req); err != nil || !again.Existing || again.ExternalID != "1" {
		t.Fatalf("second RequestChecks = %+v, %v; want the existing build", again, err)
	}
	b := fake.Builds()
	if len(b) != 1 {
		t.Fatalf("builds = %+v", b)
	}
	env := b[0].Env
	if env["GITSTACK_REQUEST"] != "01REQUEST" || env["GITSTACK_CHECKS"] != `["lint","test"]` || env["GITSTACK_TARGET"] != "review" ||
		env["GITSTACK_REVIEW"] != "R12" || env["GITSTACK_EVENT"] != "checks" || env["GITSTACK_DELIVERY"] != "01DELIVERY" ||
		env["GITSTACK_REPO"] != "acme/site" || b[0].MetaData[buildkite.MetaRequest] != "01REQUEST" || b[0].Branch != "dana/tagline" {
		t.Fatalf("build = %+v", b[0])
	}
	ups, err := ci.Poll(ctx, in, run)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, u := range ups {
		if u.Request != "01REQUEST" {
			t.Errorf("update %s names request %q", u.CheckName, u.Request)
		}
		got[u.CheckName] = u.RequestCheck
	}
	if got["api"] != "api" || got["api/lint"] != "lint" || got["api/test"] != "test" {
		t.Fatalf("requested checks = %v", got)
	}
	// A plain build answers no request.
	plain, err := ci.Request(ctx, in, connect.Tip{SHA: sha, Branch: "main", Event: "main", Ref: "refs/heads/main"})
	if err != nil {
		t.Fatal(err)
	}
	ups, _ = ci.Poll(ctx, in, plain)
	for _, u := range ups {
		if u.Request != "" || u.RequestCheck != "" {
			t.Errorf("a plain build's update names a request: %+v", u)
		}
	}
	// The cancel finds the request's build by its meta-data.
	if err := ci.CancelChecks(ctx, in, req, connect.Run{}); err != nil {
		t.Fatal(err)
	}
	ups, _ = ci.Poll(ctx, in, run)
	if ups[0].Outcome != checks.OutcomeCancelled {
		t.Fatalf("after the cancel: %+v", ups[0])
	}
	// Cancelling again stops nothing and is no error.
	if err := ci.CancelChecks(ctx, in, req, run); err != nil {
		t.Fatalf("second cancel = %v", err)
	}
}
