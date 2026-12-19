package aggregate

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

func TestVerdict(t *testing.T) {
	needLGTM := []reviewpolicy.Need{{Text: "needs an LGTM", Name: "Needs an LGTM"}}
	ok := checkpolicy.Result{State: checkpolicy.StateSuccess}
	for _, tt := range []struct {
		name        string
		in          VerdictInput
		want        string
		provisional bool
	}{
		{"approved", VerdictInput{Approved: true, LGTMs: 1, Checks: ok}, "Approved", false},
		{"approved, checks off", VerdictInput{Approved: true, LGTMs: 1, Checks: checkpolicy.Result{State: checkpolicy.StateDisabled}}, "Approved", false},
		{"no LGTM needed", VerdictInput{Approved: true, Checks: ok}, "No approval needed", false},
		{"no LGTM needed, checks off", VerdictInput{Approved: true, Checks: checkpolicy.Result{State: checkpolicy.StateDisabled}}, "No approval needed", false},
		{"needs an LGTM", VerdictInput{Needs: needLGTM, Checks: ok}, "Needs an LGTM", false},
		{"waiting on one check", VerdictInput{Approved: true, Pending: []string{"triage"}, Checks: ok}, "Waiting on triage", true},
		{"waiting on several", VerdictInput{Needs: needLGTM, Pending: []string{"triage", "lint", "docs"}}, "Waiting on triage, lint and docs", true},
		{"policy broken", VerdictInput{Approved: true, Checks: checkpolicy.Result{State: checkpolicy.StateMissing, Broken: []string{"triage"}}}, "Policy broken", false},
		{"errored", VerdictInput{Approved: true, Checks: checkpolicy.Result{State: checkpolicy.StateFailure, Errored: []string{"a", "b"}}}, "2 checks errored", false},
		{"failing", VerdictInput{Approved: true, Checks: checkpolicy.Result{State: checkpolicy.StateFailure, Failing: []string{"a"}}}, "1 check failing", false},
		{"blocked", VerdictInput{PolicyBlocked: true, Needs: []reviewpolicy.Need{{Name: "Query from input", Block: true}}}, "Blocked", false},
		{"running", VerdictInput{Approved: true, Checks: checkpolicy.Result{State: checkpolicy.StatePending}}, "Checks running", false},
		{"not reported", VerdictInput{Approved: true, Checks: checkpolicy.Result{State: checkpolicy.StateMissing}}, "Checks not reported", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, prov := Verdict(tt.in)
			if got != tt.want || prov != tt.provisional {
				t.Fatalf("Verdict = %q %v, want %q %v", got, prov, tt.want, tt.provisional)
			}
		})
	}
}

func TestListFindings(t *testing.T) {
	if listFindings(nil, nil) != nil {
		t.Fatal("findings of no results")
	}
	f := func(key, sev, path, msg string, dismissed bool) policyscript.Finding {
		return policyscript.Finding{Key: key, Severity: sev, Path: path, Line: 1, Message: msg, Dismissed: dismissed}
	}
	results := map[string]policyscript.CheckResult{
		"triage": {State: policyscript.CheckDone, Findings: []policyscript.Finding{
			f("a", "low", "a.go", "nit", false),
			f("b", "high", "db/q.go", "Query from input", false),
			f("c", "high", "x.go", "dismissed one", true),
			f("d", "medium", "m.go", "medium one", false),
		}},
		"lint": {State: policyscript.CheckDone, Findings: []policyscript.Finding{
			f("e", "high", "e.go", "high, not blocking", false),
			f("g", "low", "g.go", "low two", false),
			f("h", "low", "h.go", "low three", false),
		}},
	}
	approval := &Approval{Needs: []reviewpolicy.Need{{Name: "Query from input", Key: "db/q.go", Block: true}}}
	got := listFindings(results, approval)
	if got.Total != 7 || len(got.Top) != maxFindings {
		t.Fatalf("total %d, top %d", got.Total, len(got.Top))
	}
	keys := ""
	for _, x := range got.Top {
		keys += x.Key
	}
	if keys != "bedgh" || !got.Top[0].Blocking || got.Top[0].Check != "triage" || got.Top[1].Blocking {
		t.Fatalf("order = %s %+v", keys, got.Top)
	}
}
