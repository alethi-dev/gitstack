package httpapi

import (
	"encoding/json"
	"testing"
	"time"
)

// startedView is what the review detail, a signals list row and a manifest
// row each say about a started run on R1.
type startedView struct {
	state, at, tip string
}

func checksStartedViews(t *testing.T, f dispatchLandFixture) (detail, list, branch startedView) {
	t.Helper()
	res := doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	var d struct {
		Checks struct {
			State      string `json:"state"`
			StartedAt  string `json:"started_at"`
			StartedTip string `json:"started_tip"`
		} `json:"checks"`
	}
	if err := json.NewDecoder(res.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	type row struct {
		ReviewID         string `json:"review_id"`
		ChecksState      string `json:"checks_state"`
		ChecksStartedAt  string `json:"checks_started_at"`
		ChecksStartedTip string `json:"checks_started_tip"`
	}
	res = doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews?status=open&signals=1&limit=10", "test-token")
	var l struct {
		Reviews []row `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&l); err != nil || len(l.Reviews) != 1 {
		t.Fatalf("list = %+v, %v", l, err)
	}
	res.Body.Close()
	res = doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/branches/feat/manifest", "test-token")
	var m struct {
		Reviews []row `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&m); err != nil || len(m.Reviews) != 1 {
		t.Fatalf("manifest = %+v, %v", m, err)
	}
	res.Body.Close()
	lr, mr := l.Reviews[0], m.Reviews[0]
	return startedView{d.Checks.State, d.Checks.StartedAt, d.Checks.StartedTip},
		startedView{lr.ChecksState, lr.ChecksStartedAt, lr.ChecksStartedTip},
		startedView{mr.ChecksState, mr.ChecksStartedAt, mr.ChecksStartedTip}
}

// Until GitHub reports, a dispatched run's tip reads missing; the review
// detail, the list's signal rows and the branch manifest's rows all say a
// run was started on that tip, and when.
func TestChecksStartedReported(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	d, l, b := checksStartedViews(t, f)
	for name, v := range map[string]startedView{"detail": d, "list": l, "manifest": b} {
		if v.state != "missing" || v.at != "" || v.tip != "" {
			t.Fatalf("%s before a run: %+v; want missing, not started", name, v)
		}
	}

	before := time.Now().Add(-time.Second)
	if status, _, e := postChecksRun(t, f); status != 202 {
		t.Fatalf("checks/run = %d %+v", status, e)
	}
	d, l, b = checksStartedViews(t, f)
	for name, v := range map[string]startedView{"detail": d, "list": l, "manifest": b} {
		at, err := time.Parse(time.RFC3339, v.at)
		if v.state != "missing" || v.tip != f.tip || err != nil || at.Before(before.Truncate(time.Second)) || at.After(time.Now()) {
			t.Fatalf("%s after the dispatch: %+v (%v); want missing, started on %s just now", name, v, err, f.tip)
		}
	}
}
