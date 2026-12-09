package httpapi

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// An errored check is sent to its builder again, on the same target; a
// passing one is not rerun, and the gate reads the new request.
func TestRerunResendsErroredCheck(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	id, token := webhookBuilder(t, c, "triage-bot")
	// Read after the builder is added, which the record counts.
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	target := connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"}
	req, err := c.srv.RequestChecks(ctx, rec, id, target, []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}, {Name: "lint"}})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/repos/tester/demo/commits/" + main + "/checks"
	for _, body := range []map[string]any{
		{"request": req.ID, "name": "triage", "outcome": "error"},
		{"request": req.ID, "name": "lint", "outcome": "pass"},
	} {
		if status, got := c.do(t, "POST", token, path, body); status != 201 {
			t.Fatalf("report %v = %d %v", body, status, got)
		}
	}
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"lint", "triage"}, Specs: []checkpolicy.Spec{
		{Name: "triage", Builder: "triage-bot", Review: "R7", Tip: main}, {Name: "lint", Builder: "triage-bot", Review: "R7", Tip: main},
	}}
	evaluate := func() checkpolicy.Result {
		t.Helper()
		br, err := c.srv.requestedFor(ctx, rec, []string{main}, policy)
		if err != nil {
			t.Fatal(err)
		}
		return checkpolicy.EvaluateRequested(policy, br, main)
	}
	before := evaluate()
	if before.State != checkpolicy.StateFailure || len(before.Errored) != 1 || before.Errored[0] != "triage" {
		t.Fatalf("before = %+v", before)
	}
	if rows := rerunRows(before, "lint", "", "R7", false); len(rows) != 0 {
		t.Fatalf("a passing check is rerunnable: %+v", rows)
	}
	rows := rerunRows(before, "", "", "R7", false)
	if len(rows) != 1 || rows[0].Name != "triage" {
		t.Fatalf("rerun all = %+v", rows)
	}
	reruns, err := c.srv.rerunChecks(ctx, rec, rows)
	if err != nil || len(reruns) != 1 || reruns[0]["builder"] != "triage-bot" {
		t.Fatalf("reruns = %v %v", reruns, err)
	}
	again, ok, err := c.srv.ciRequests.GetCheckRequest(ctx, reruns[0]["request"].(string))
	if err != nil || !ok {
		t.Fatalf("new request = %v %v", ok, err)
	}
	if again.ID == req.ID || again.SHA != main || again.ReviewID != "R7" || again.IntegrationID != id ||
		len(again.Checks) != 1 || again.Checks[0].Name != "triage" || len(again.Checks[0].Labels) != 1 {
		t.Fatalf("new request = %+v", again)
	}
	// The newest request of triage has no result yet: running again.
	if after := evaluate(); after.State != checkpolicy.StatePending || len(after.Pending) != 1 || after.Pending[0] != "triage" {
		t.Fatalf("after = %+v", after)
	}
}

// A review's advisory check that shares its name with the base's reruns
// only its own builder's request when Rerun names the builder, and Rerun
// all leaves it alone.
func TestRerunOfAnAdvisoryRowRerunsOnlyItsBuilder(t *testing.T) {
	t.Parallel()
	c, _, main := ciEventsServer(t)
	ctx := context.Background()
	botID, botToken := webhookBuilder(t, c, "triage-bot")
	ghaID, ghaToken := webhookBuilder(t, c, "gha")
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	target := connect.Target{Kind: connect.TargetReview, Review: "R7", SHA: main, Stack: "dana/x"}
	path := "/api/v1/repos/tester/demo/commits/" + main + "/checks"
	for _, b := range []struct{ id, token string }{{botID, botToken}, {ghaID, ghaToken}} {
		req, err := c.srv.RequestChecks(ctx, rec, b.id, target, []connect.CheckSpec{{Name: "triage"}})
		if err != nil {
			t.Fatal(err)
		}
		if status, got := c.do(t, "POST", b.token, path, map[string]any{"request": req.ID, "name": "triage", "outcome": "error"}); status != 201 {
			t.Fatalf("report = %d %v", status, got)
		}
	}
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"triage"}, Specs: []checkpolicy.Spec{
		{Name: "triage", Builder: "triage-bot", Review: "R7", Tip: main},
		{Name: "triage", Builder: "gha", Review: "R7", Tip: main, Advisory: true},
	}}
	br, err := c.srv.requestedFor(ctx, rec, []string{main}, policy)
	if err != nil {
		t.Fatal(err)
	}
	result := checkpolicy.EvaluateRequested(policy, br, main)
	rows := rerunRows(result, "triage", "gha", "R7", false)
	if len(rows) != 1 || rows[0].BuilderName != "gha" || !rows[0].Advisory {
		t.Fatalf("advisory rerun rows = %+v", rows)
	}
	reruns, err := c.srv.rerunChecks(ctx, rec, rows)
	if err != nil || len(reruns) != 1 || reruns[0]["builder"] != "gha" {
		t.Fatalf("reruns = %v %v", reruns, err)
	}
	again, _, err := c.srv.ciRequests.GetCheckRequest(ctx, reruns[0]["request"].(string))
	if err != nil || again.IntegrationID != ghaID {
		t.Fatalf("advisory rerun went to %q, want gha (%v)", again.IntegrationID, err)
	}
	if all := rerunRows(result, "", "", "R7", false); len(all) != 1 || all[0].BuilderName != "triage-bot" {
		t.Fatalf("rerun all = %+v; want triage-bot's row only", all)
	}
}

// Rerun on a contributor's lane needs the standing CI approval the
// planner needs: with it, an errored check goes back to its builder;
// before one is given, or once it is withdrawn, nobody reruns it, a
// writer included.
func TestRerunOnALaneNeedsAStandingApproval(t *testing.T) {
	t.Parallel()
	l := newLaneCITest(t, nil, false)
	l.connect(t)
	ctx := context.Background()
	rerun := func() (int, map[string]any) {
		t.Helper()
		return l.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/reviews/R1/checks/build/rerun", map[string]any{})
	}
	if status, out := rerun(); status != 409 || outErrCode(out) != "lane_ci" {
		t.Fatalf("rerun before an approval = %d %v; want 409 lane_ci", status, out)
	}
	if status, out := l.approve(t, "test-token", nil); status != 200 {
		t.Fatalf("approve = %d %v", status, out)
	}
	req := l.requests(t)[l.c1]
	if err := l.srv.checkResults().RecordResult(ctx, checks.Result{RequestID: req.ID, CheckName: "build", RepoID: l.rec.ID,
		IntegrationID: req.IntegrationID, CommitSHA: l.c1, Outcome: checks.OutcomeError}); err != nil {
		t.Fatal(err)
	}
	status, out := rerun()
	if reruns, _ := out["reruns"].([]any); status != 202 || len(reruns) != 1 {
		t.Fatalf("rerun under the approval = %d %v; want the build sent again", status, out)
	}
	tester, _ := l.srv.users.ByHandle(ctx, "tester")
	if ok, err := l.srv.laneCI.Cancel(ctx, l.rec.ID, "R1", l.c1, tester.ULID); err != nil || !ok {
		t.Fatalf("withdraw = %v %v", ok, err)
	}
	if status, out := rerun(); status != 409 || outErrCode(out) != "lane_ci" {
		t.Fatalf("rerun after the approval was withdrawn = %d %v; want 409 lane_ci", status, out)
	}
}

// Rerun all sends the errored checks; with failing (gs checks rerun) it
// sends the failed ones too. Passing and advisory checks stay put.
func TestRerunAllFailingAddsFailedChecks(t *testing.T) {
	t.Parallel()
	result := checkpolicy.Result{Rows: []checkpolicy.Row{
		{Name: "lint", State: checkpolicy.RowErrored, RequestID: "a"},
		{Name: "test", State: checkpolicy.RowFailing, RequestID: "b"},
		{Name: "docs", State: checkpolicy.RowPassing, RequestID: "c"},
		{Name: "style", State: checkpolicy.RowFailing, RequestID: "d", Advisory: true},
	}}
	names := func(rows []checkpolicy.Row) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Name)
		}
		return out
	}
	if got := names(rerunRows(result, "", "", "R7", false)); !slices.Equal(got, []string{"lint"}) {
		t.Errorf("rerun all = %v; want [lint]", got)
	}
	if got := names(rerunRows(result, "", "", "R7", true)); !slices.Equal(got, []string{"lint", "test"}) {
		t.Errorf("rerun all failing = %v; want [lint test]", got)
	}
}
