package httpapi

import (
	"context"
	"testing"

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
	if rows := rerunRows(before, "lint", "R7"); len(rows) != 0 {
		t.Fatalf("a passing check is rerunnable: %+v", rows)
	}
	rows := rerunRows(before, "", "R7")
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
