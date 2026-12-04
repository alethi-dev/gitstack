package autorevert

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// neutral is GitHub's rows as the checks table holds them, each kept.
func neutral(cs []githubinbound.Check) []checks.Check {
	out := make([]checks.Check, 0, len(cs))
	for _, c := range cs {
		out = append(out, githubinbound.NeutralRow(c))
	}
	return out
}

func run(name, status, conclusion string, id int64) githubinbound.Check {
	return githubinbound.Check{CheckName: name, Kind: "check_run", Status: status, Conclusion: conclusion, GitHubID: id}
}

func TestClassify(t *testing.T) {
	for _, tt := range []struct {
		c    githubinbound.Check
		want Result
	}{
		{run("b", "completed", "success", 1), Pass},
		{run("b", "completed", "skipped", 1), Unknown},
		{run("b", "completed", "neutral", 1), Unknown},
		{run("b", "completed", "failure", 1), Fail},
		{run("b", "completed", "timed_out", 1), Fail},
		{run("b", "completed", "startup_failure", 1), Fail},
		// A land burst cancels the runs below its tip: no result, not red.
		{run("b", "completed", "cancelled", 1), Cancelled},
		{run("b", "completed", "stale", 1), Unknown},
		{run("b", "in_progress", "", 1), Running},
		{run("b", "queued", "", 1), Running},
		{githubinbound.Check{CheckName: "b", Kind: "status", Conclusion: "success"}, Pass},
		{githubinbound.Check{CheckName: "b", Kind: "status", Conclusion: "error"}, Fail},
		{githubinbound.Check{CheckName: "b", Kind: "status", Conclusion: "pending"}, Running},
	} {
		if got := Classify(githubinbound.NeutralRow(tt.c)); got != tt.want {
			t.Errorf("Classify(%s %s %s) = %s; want %s", tt.c.Kind, tt.c.Status, tt.c.Conclusion, got, tt.want)
		}
	}
}

func TestJudge(t *testing.T) {
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build", "lint"}}
	for _, tt := range []struct {
		name    string
		policy  checkpolicy.Policy
		checks  []githubinbound.Check
		want    Verdict
		failing []string
	}{
		{"checks off judges green", checkpolicy.Policy{}, []githubinbound.Check{run("build", "completed", "failure", 1)}, VerdictGreen, nil},
		{"no required names judges green", checkpolicy.Policy{Enabled: true}, nil, VerdictGreen, nil},
		{"all pass", policy, []githubinbound.Check{run("build", "completed", "success", 1), run("lint", "completed", "success", 2)}, VerdictGreen, nil},
		{"one fails", policy, []githubinbound.Check{run("build", "completed", "failure", 1), run("lint", "in_progress", "", 2)}, VerdictRed, []string{"build"}},
		{"failures sorted", policy, []githubinbound.Check{run("lint", "completed", "failure", 2), run("build", "completed", "failure", 1)}, VerdictRed, []string{"build", "lint"}},
		{"running", policy, []githubinbound.Check{run("build", "completed", "success", 1), run("lint", "queued", "", 2)}, VerdictPending, nil},
		{"missing", policy, []githubinbound.Check{run("build", "completed", "success", 1)}, VerdictNoResult, nil},
		{"cancelled", policy, []githubinbound.Check{run("build", "completed", "cancelled", 1), run("lint", "completed", "success", 2)}, VerdictNoResult, nil},
		// The nightly run reports skipped jobs on the tip over the real ones.
		{"skipped is no result", policy, []githubinbound.Check{run("build", "completed", "skipped", 1), run("lint", "completed", "success", 2)}, VerdictNoResult, nil},
		{"neutral is no result", policy, []githubinbound.Check{run("build", "completed", "neutral", 1), run("lint", "completed", "success", 2)}, VerdictNoResult, nil},
		{"running beats missing", policy, []githubinbound.Check{run("build", "queued", "", 1)}, VerdictPending, nil},
		{"only optional checks fail", policy, []githubinbound.Check{run("build", "completed", "success", 1), run("lint", "completed", "success", 2), run("e2e", "completed", "failure", 3)}, VerdictGreen, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			j := Judge(tt.policy, neutral(tt.checks))
			if j.Verdict != tt.want {
				t.Fatalf("verdict = %s; want %s", j.Verdict, tt.want)
			}
			var names []string
			for _, f := range j.Failing {
				names = append(names, f.Name)
			}
			if len(names) != len(tt.failing) {
				t.Fatalf("failing = %v; want %v", names, tt.failing)
			}
			for i := range names {
				if names[i] != tt.failing[i] {
					t.Fatalf("failing = %v; want %v", names, tt.failing)
				}
			}
		})
	}
}

// A failure in setup is no result: it never makes a commit red, but a real
// failure beside it still does.
func TestMarkSetup(t *testing.T) {
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build", "lint"}}
	both := Judge(policy, neutral([]githubinbound.Check{run("build", "completed", "failure", 1), run("lint", "completed", "failure", 2)}))

	j := markSetup(policy, both, map[string]bool{"build": true, "lint": true})
	if j.Verdict != VerdictNoResult || len(j.Failing) != 0 || len(j.Setup) != 2 || len(j.NoResult) != 2 || j.Checks["build"].Result != SetupFail {
		t.Fatalf("all in setup: %+v; want no result, both in Setup and NoResult", j)
	}
	j = markSetup(policy, both, map[string]bool{"build": true})
	if j.Verdict != VerdictRed || len(j.Failing) != 1 || j.Failing[0].Name != "lint" || len(j.Setup) != 1 || j.Setup[0].Name != "build" {
		t.Fatalf("one in setup, one real: %+v; want red on lint", j)
	}
	if f := j.failed(); len(f) != 2 || f[0].Name != "build" || f[1].Name != "lint" {
		t.Fatalf("failed() = %+v; want both, by name", f)
	}
	if both.Checks["build"].Result != Fail {
		t.Fatal("markSetup changed the judgement it was given")
	}
	running := Judge(policy, neutral([]githubinbound.Check{run("build", "completed", "failure", 1), run("lint", "in_progress", "", 2)}))
	if j := markSetup(policy, running, map[string]bool{"build": true}); j.Verdict != VerdictPending || j.Complete {
		t.Fatalf("setup failure beside a running check: %s complete %v; want pending", j.Verdict, j.Complete)
	}
}
