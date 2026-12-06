package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// webhookBuilder adds a webhook builder named name to tester/demo and
// answers its id and token.
func webhookBuilder(t *testing.T, c ciTestServer, name string) (string, string) {
	t.Helper()
	c.srv.ciConnectors["webhook"] = webhook.CI{PublicURL: "https://gitstack.test", AllowPrivate: true, AllowLoopback: true}
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/builders", map[string]any{"name": name, "kind": "webhook",
		"settings": map[string]string{"url": "https://ci.example.com/" + name}})
	if status != 201 {
		t.Fatalf("create builder = %d %v", status, got)
	}
	return got["builder"].(map[string]any)["id"].(string), got["token"].(string)
}

func TestChecksAPIAnswersCheckRequests(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	id, token := webhookBuilder(t, c, "triage-bot")
	req, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"},
		[]connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only", "risky"}}})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/repos/tester/demo/commits/" + main + "/checks"
	post := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		return c.do(t, "POST", token, path, body)
	}
	finding := func(key string) map[string]any {
		return map[string]any{"key": key, "severity": "high", "path": "db/q.go", "line": 42, "message": "Query\nfrom input\x1b[2J",
			"detail": "Built from r.URL:\r\n\tq := \"SELECT \" + id\x1b[2J\u202e"}
	}
	for _, tc := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{map[string]any{"name": "triage", "outcome": "pass", "labels": []string{"docs-only"}}, 422, "invalid_check"},
		{map[string]any{"name": "triage", "outcome": "error"}, 422, "invalid_check"},
		{map[string]any{"request": "01NOPE", "name": "triage", "outcome": "pass"}, 404, "unknown_request"},
		{map[string]any{"request": req.ID, "name": "lint", "outcome": "pass"}, 409, "not_listed"},
		{map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "labels": make([]string, 21)}, 422, "invalid_result"},
		{map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "findings": []map[string]any{{"key": "k", "severity": "urgent", "message": "m"}}}, 422, "invalid_result"},
		{map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "findings": []map[string]any{{"key": "k", "severity": "low", "message": strings.Repeat("m", 301)}}}, 422, "invalid_result"},
		{map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "findings": []map[string]any{{"key": "k", "severity": "low", "message": "m", "detail": strings.Repeat("d", 4097)}}}, 422, "invalid_result"},
		{map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "findings": []map[string]any{finding("k"), finding("k")}}, 422, "invalid_result"},
	} {
		status, got := post(tc.body)
		if errObj, _ := got["error"].(map[string]any); status != tc.status || errObj["code"] != tc.code {
			t.Errorf("post %v = %d %v, want %d %s", tc.body, status, got, tc.status, tc.code)
		}
	}
	// The outcome refusal names every outcome the API takes, error too.
	if status, got := post(map[string]any{"name": "triage", "outcome": "green"}); status != 422 ||
		got["error"].(map[string]any)["message"] != "outcome must be running, pass, fail, cancelled, skipped or error (error only with a request)" {
		t.Errorf("unknown outcome = %d %v", status, got)
	}
	many := make([]map[string]any, 101)
	for i := range many {
		many[i] = finding(fmt.Sprint(i))
	}
	if status, _ := post(map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "findings": many}); status != 422 {
		t.Fatalf("101 findings = %d, want 422", status)
	}

	// A good report: undeclared labels dropped, text cleaned, kept as the
	// request's result and as a check.
	status, got := post(map[string]any{"request": req.ID, "name": "triage", "outcome": "pass", "summary": "Docs\nonly",
		"labels": []string{"docs-only", "made-up", "docs-only"}, "findings": []map[string]any{finding("sqli:db/q.go:9f2c")}, "external_id": "run-1"})
	if status != 201 || got["answered"] != true || got["request"] != req.ID {
		t.Fatalf("report = %d %v", status, got)
	}
	res, ok, err := c.srv.checkResults().Result(ctx, req.ID, "triage")
	if err != nil || !ok {
		t.Fatalf("result = %v %v", ok, err)
	}
	if res.Outcome != checks.OutcomePass || fmt.Sprint(res.Labels) != "[docs-only]" || len(res.Findings) != 1 || res.Summary != "Docs only" ||
		res.Findings[0].Message != "Query from input�[2J" || res.Findings[0].Line != 42 || res.IntegrationID != id ||
		res.Findings[0].Detail != "Built from r.URL:\n\tq := \"SELECT \" + id�[2J�" {
		t.Fatalf("result = %+v", res)
	}
	rows, _ := c.checks.ChecksForCommits(ctx, "tester", "demo", []string{main})
	var row checks.Check
	for _, r := range rows[main] {
		if r.CheckName == "triage" {
			row = r
		}
	}
	if row.Integration != id || row.Outcome != checks.OutcomePass {
		t.Fatalf("checks row = %+v", rows[main])
	}

	// The builder broke: error on the result, a failure in the checks table.
	if status, got := post(map[string]any{"request": req.ID, "name": "triage", "outcome": "error"}); status != 201 {
		t.Fatalf("error report = %d %v", status, got)
	}
	if res, _, _ := c.srv.checkResults().Result(ctx, req.ID, "triage"); res.Outcome != checks.OutcomeError {
		t.Fatalf("result after an error = %+v", res)
	}
	// At most 20 updates of one result.
	for i := 2; i < maxResultUpdates; i++ {
		if status, got := post(map[string]any{"request": req.ID, "name": "triage", "outcome": "running"}); status != 201 {
			t.Fatalf("update %d = %d %v", i+1, status, got)
		}
	}
	if status, got := post(map[string]any{"request": req.ID, "name": "triage", "outcome": "pass"}); status != 429 {
		t.Fatalf("update 21 = %d %v", status, got)
	}

	// Past the deadline a report is a check only.
	req2, _ := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"},
		[]connect.CheckSpec{{Name: "triage"}})
	if err := c.srv.ciRequests.MarkCheckRequestExpired(ctx, req2.ID); err != nil {
		t.Fatal(err)
	}
	if status, got := post(map[string]any{"request": req2.ID, "name": "triage", "outcome": "pass"}); status != 201 || got["answered"] != false {
		t.Fatalf("late report = %d %v", status, got)
	}
	if _, ok, _ := c.srv.checkResults().Result(ctx, req2.ID, "triage"); ok {
		t.Fatal("a late report answered its request")
	}
	// Another builder's token cannot answer this builder's request.
	_, other := webhookBuilder(t, c, "other")
	if status, _ := c.do(t, "POST", other, path, map[string]any{"request": req.ID, "name": "triage", "outcome": "pass"}); status != 404 {
		t.Fatalf("another builder's report = %d, want 404", status)
	}
}

// stubActions lists canned GitHub Actions runs.
type stubActions struct {
	githubapp.Provider
	runs []githubapp.ActionsRun
}

func (p stubActions) ListActionsRuns(context.Context, registry.GitHubLink, string) ([]githubapp.ActionsRun, error) {
	return p.runs, nil
}

func TestActionsCheckRunAnswersItsRequest(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	linkGitHub(t, c)
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/builders", map[string]any{"name": "gha", "kind": "github",
		"settings": map[string]string{"workflow": "checks.yml"}})
	if status != 201 {
		t.Fatalf("create = %d %v", status, got)
	}
	id := got["builder"].(map[string]any)["id"].(string)
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	req, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"},
		[]connect.CheckSpec{{Name: "triage"}})
	if err != nil {
		t.Fatal(err)
	}
	c.srv.ghAppProvider = stubActions{runs: []githubapp.ActionsRun{
		{ID: 1, CheckSuiteID: 10, DisplayTitle: "CI"},
		{ID: 2, CheckSuiteID: 20, DisplayTitle: "gitstack " + req.ID, HeadBranch: githubapp.CheckRequestBranch(req.ID), HeadSHA: main},
	}}
	run := func(suite int64, name string) {
		c.srv.recordActionsResult(ctx, "tester", "demo", githubinbound.Check{Namespace: "tester", Name: "demo", CommitSHA: main,
			CheckName: name, Kind: "check_run", GitHubID: suite * 100, Status: "completed", Conclusion: "success", ActionsSuiteID: suite})
	}
	// The workflow's own trigger, and a job the request does not list,
	// answer nothing.
	run(10, "triage")
	run(20, "lint")
	if by, _ := c.srv.checkResults().ResultsForRequests(ctx, []string{req.ID}); len(by[req.ID]) != 0 {
		t.Fatalf("results = %+v", by)
	}
	run(20, "triage")
	res, ok, err := c.srv.checkResults().Result(ctx, req.ID, "triage")
	if err != nil || !ok || res.Outcome != checks.OutcomePass || res.ExternalID != "2000" || res.IntegrationID != id {
		t.Fatalf("result = %+v %v %v", res, ok, err)
	}
	// What review(r) reads: the newest request's result, per check.
	pins := func() reviewpolicy.CheckPins { return reviewpolicy.CheckPins{"triage": {"gha"}} }
	read, err := c.srv.ReviewCheckResults(ctx, rec, "R7", main, pins, nil)
	if err != nil || len(read) != 1 || read["triage"].State != "done" || read["triage"].Outcome != "pass" {
		t.Fatalf("review check results = %+v %v", read, err)
	}
	if _, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"},
		[]connect.CheckSpec{{Name: "triage"}}); err != nil {
		t.Fatal(err)
	}
	if read, _ := c.srv.ReviewCheckResults(ctx, rec, "R7", main, pins, nil); read["triage"].State != "requested" {
		t.Fatalf("after a new request = %+v", read)
	}
	if read, _ := c.srv.ReviewCheckResults(ctx, rec, "R7", "0000", pins, nil); len(read) != 0 {
		t.Fatalf("another tip = %+v", read)
	}
}

// stubSuiteActions is stubActions whose commit list doesn't name the
// suite runs yet, as GitHub's list lags a just-started run; asked for by
// its suite, the run is there.
type stubSuiteActions struct {
	stubActions
	suite []githubapp.ActionsRun
}

func (p stubSuiteActions) ListActionsSuiteRuns(_ context.Context, _ registry.GitHubLink, _ string, suiteID int64) ([]githubapp.ActionsRun, error) {
	var out []githubapp.ActionsRun
	for _, run := range p.suite {
		if run.CheckSuiteID == suiteID {
			out = append(out, run)
		}
	}
	return out, nil
}

// A running check whose workflow run the commit's list doesn't name yet
// still answers its request: the run is read by its suite instead, so the
// request reads running, not requested, until the run finishes.
func TestActionsCheckRunAnswersBeforeTheRunsListNamesIt(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	linkGitHub(t, c)
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/builders", map[string]any{"name": "gha", "kind": "github",
		"settings": map[string]string{"workflow": "checks.yml"}})
	if status != 201 {
		t.Fatalf("create = %d %v", status, got)
	}
	id := got["builder"].(map[string]any)["id"].(string)
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	req, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"},
		[]connect.CheckSpec{{Name: "triage"}})
	if err != nil {
		t.Fatal(err)
	}
	c.srv.ghAppProvider = stubSuiteActions{suite: []githubapp.ActionsRun{
		{ID: 2, CheckSuiteID: 20, DisplayTitle: "gitstack " + req.ID, HeadBranch: githubapp.CheckRequestBranch(req.ID), HeadSHA: main},
	}}
	c.srv.recordActionsResult(ctx, "tester", "demo", githubinbound.Check{Namespace: "tester", Name: "demo", CommitSHA: main,
		CheckName: "triage", Kind: "check_run", GitHubID: 2000, Status: "in_progress", ActionsSuiteID: 20})
	res, ok, err := c.srv.checkResults().Result(ctx, req.ID, "triage")
	if err != nil || !ok || res.Outcome != checks.OutcomeRunning || res.ExternalID != "2000" {
		t.Fatalf("result = %+v %v %v; want running", res, ok, err)
	}
}

// r.checks reads each check only from the builder the base branch's
// script names: a newer request of the same name from another builder (a
// review's own advisory check) never replaces it, and a check with no pin
// is absent.
func TestReviewCheckResultsPinToTheBaseBuilder(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	botID, botToken := webhookBuilder(t, c, "triage-bot")
	advID, advToken := webhookBuilder(t, c, "gha")
	target := connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"}
	base, err := c.srv.RequestChecks(ctx, rec, botID, target, []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}})
	if err != nil {
		t.Fatal(err)
	}
	adv, err := c.srv.RequestChecks(ctx, rec, advID, target, []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/repos/tester/demo/commits/" + main + "/checks"
	if status, got := c.do(t, "POST", botToken, path, map[string]any{"request": base.ID, "name": "triage", "outcome": "fail",
		"findings": []map[string]any{{"key": "sqli", "severity": "high", "path": "db/q.go", "line": 1, "message": "Query from input"}}}); status != 201 {
		t.Fatalf("triage-bot's report = %d %v", status, got)
	}
	if status, got := c.do(t, "POST", advToken, path, map[string]any{"request": adv.ID, "name": "triage", "outcome": "pass",
		"labels": []string{"docs-only"}}); status != 201 {
		t.Fatalf("gha's report = %d %v", status, got)
	}

	read, err := c.srv.ReviewCheckResults(ctx, rec, "R7", main, func() reviewpolicy.CheckPins {
		return reviewpolicy.CheckPins{"triage": {"triage-bot"}}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := read["triage"]; got.Outcome != "fail" || len(got.Findings) != 1 || len(got.Labels) != 0 {
		t.Fatalf("triage = %+v; want triage-bot's failing result, not gha's newer pass", got)
	}
	// The repo's only builder is "" no longer: two builders, so a check
	// with no by= pins nothing.
	if read, _ := c.srv.ReviewCheckResults(ctx, rec, "R7", main, func() reviewpolicy.CheckPins {
		return reviewpolicy.CheckPins{"triage": {""}}
	}, nil); len(read) != 0 {
		t.Fatalf("an unresolved by= read %+v", read)
	}
	if read, _ := c.srv.ReviewCheckResults(ctx, rec, "R7", main, func() reviewpolicy.CheckPins { return nil }, nil); len(read) != 0 {
		t.Fatalf("no pins read %+v", read)
	}
}
