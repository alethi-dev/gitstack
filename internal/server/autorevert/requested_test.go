package autorevert

import (
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

func TestRequestedRows(t *testing.T) {
	const sha, ref = "c0ffee", "refs/heads/main"
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	req := func(id, builder string, at time.Time, names ...string) cirequests.CheckRequest {
		var specs []connect.CheckSpec
		for _, n := range names {
			specs = append(specs, connect.CheckSpec{Name: n})
		}
		return cirequests.CheckRequest{ID: id, RepoID: "01REPO", IntegrationID: builder, Target: connect.TargetPush, Ref: ref, SHA: sha,
			Checks: specs, CreatedAt: at}
	}
	res := func(id, builder, name string, o checks.Outcome) checks.Result {
		return checks.Result{RequestID: id, IntegrationID: builder, CheckName: name, CommitSHA: sha, Outcome: o, CompletedAt: "t", UpdatedAt: "t"}
	}
	judge := func(rows []checks.Check, names ...string) Judgement { return Judge(RequiredPolicy(names), rows) }
	builders := map[string]string{"build": "01HOOK"}
	kinds := map[string]string{"01HOOK": "webhook", "01OTHER": "webhook"}

	t.Run("the requested failing result reverts", func(t *testing.T) {
		rows := RequestedRows(sha, ref, builders, kinds, []cirequests.CheckRequest{req("Q1", "01HOOK", t0, "build")},
			map[string][]checks.Result{"Q1": {res("Q1", "01HOOK", "build", checks.OutcomeFail)}})
		j := judge(rows, "build")
		if j.Verdict != VerdictRed || j.Failing[0].Request != "Q1" || j.Failing[0].Kind != "webhook" {
			t.Fatalf("judgement = %+v", j)
		}
	})
	t.Run("a run no request asked for never counts", func(t *testing.T) {
		// No push request lists build: a run the GitHub mirror or a manual
		// trigger reported has nothing to answer.
		other := req("Q1", "01HOOK", t0, "lint")
		review := req("Q2", "01HOOK", t0, "build")
		review.Target = connect.TargetReview
		if rows := RequestedRows(sha, ref, builders, kinds, []cirequests.CheckRequest{other, review},
			map[string][]checks.Result{"Q2": {res("Q2", "01HOOK", "build", checks.OutcomeFail)}}); len(rows) != 0 {
			t.Fatalf("rows = %+v", rows)
		}
	})
	t.Run("another builder's failing result never reverts", func(t *testing.T) {
		rows := RequestedRows(sha, ref, builders, kinds,
			[]cirequests.CheckRequest{req("Q1", "01HOOK", t0, "build"), req("Q2", "01OTHER", t0.Add(time.Minute), "build")},
			map[string][]checks.Result{"Q1": {res("Q1", "01HOOK", "build", checks.OutcomePass)}, "Q2": {res("Q2", "01OTHER", "build", checks.OutcomeFail)}})
		if j := judge(rows, "build"); j.Verdict != VerdictGreen {
			t.Fatalf("judgement = %+v; want the by= builder's pass to decide", j)
		}
		rows = RequestedRows(sha, ref, builders, kinds, []cirequests.CheckRequest{req("Q2", "01OTHER", t0, "build")},
			map[string][]checks.Result{"Q2": {res("Q2", "01OTHER", "build", checks.OutcomeFail)}})
		if len(rows) != 0 {
			t.Fatalf("another builder's request answered: %+v", rows)
		}
	})
	t.Run("error, timeout and cancel give no verdict; silence is pending", func(t *testing.T) {
		expired := req("Q2", "01HOOK", t0, "build")
		expired.ExpiredAt = t0.Add(time.Hour)
		cancelled := req("Q3", "01HOOK", t0, "build")
		cancelled.State = cirequests.StateCancelled
		for _, tt := range []struct {
			name string
			r    cirequests.CheckRequest
			res  []checks.Result
			want Verdict
		}{
			{"error", req("Q1", "01HOOK", t0, "build"), []checks.Result{res("Q1", "01HOOK", "build", checks.OutcomeError)}, VerdictNoResult},
			{"timeout", expired, nil, VerdictNoResult},
			{"cancelled", cancelled, []checks.Result{res("Q3", "01HOOK", "build", checks.OutcomeFail)}, VerdictNoResult},
			{"not reported", req("Q4", "01HOOK", t0, "build"), nil, VerdictPending},
		} {
			rows := RequestedRows(sha, ref, builders, kinds, []cirequests.CheckRequest{tt.r}, map[string][]checks.Result{tt.r.ID: tt.res})
			if j := judge(rows, "build"); j.Verdict != tt.want {
				t.Errorf("%s: verdict %s, want %s", tt.name, j.Verdict, tt.want)
			}
		}
	})
	t.Run("a re-request is a newer run of the same check", func(t *testing.T) {
		reqs := []cirequests.CheckRequest{req("Q1", "01HOOK", t0, "build"), req("Q2", "01HOOK", t0.Add(time.Minute), "build")}
		results := map[string][]checks.Result{"Q1": {res("Q1", "01HOOK", "build", checks.OutcomeFail)}}
		first := judge(RequestedRows(sha, ref, builders, kinds, reqs[:1], results), "build")
		again := judge(RequestedRows(sha, ref, builders, kinds, reqs, results), "build")
		if again.Verdict != VerdictPending || again.Checks["build"].Request != "Q2" || again.Checks["build"].sameRun(first.Failing[0]) {
			t.Fatalf("after the re-request = %+v", again)
		}
	})
}
