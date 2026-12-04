package aggregate

import (
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

func TestSummarizeChecks(t *testing.T) {
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build", "e2e", "test"}}
	reported := []githubinbound.Check{
		{CheckName: "test", Status: "completed", Conclusion: "failure", DetailsURL: "https://ci/test"},
		{CheckName: "build", GitHubID: 2, Status: "in_progress", DetailsURL: "https://ci/build"},
		{CheckName: "preview", Status: "in_progress"},
		{CheckName: "lint", Status: "completed", Conclusion: "success"},
		// The run of build that failed before its re-run (run 2) started:
		// the newest run decides, so the name reads running.
		{CheckName: "build", GitHubID: 1, Status: "completed", Conclusion: "failure", DetailsURL: "https://ci/build-1"},
	}
	got := SummarizeChecks(policy, checkpolicy.Evaluate(policy, githubinbound.Neutral(reported)), githubinbound.Neutral(reported))
	want := &Checks{
		State: "missing",
		Required: []CheckRow{
			{Name: "test", State: CheckFailing, URL: "https://ci/test"},
			{Name: "build", State: CheckRunning, URL: "https://ci/build"},
			{Name: "e2e", State: CheckMissing},
		},
		Optional: []CheckRow{
			{Name: "preview", State: CheckRunning},
			{Name: "lint", State: CheckPassing},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SummarizeChecks = %+v\nwant %+v", got, want)
	}
}

// TestSummarizeChecksCancelledIsNotFailing pins the bar for a cancelled
// run: a required check whose newest run was cancelled reads missing (not
// reported), never failing, and a newer run of it replaces the cancelled
// row.
func TestSummarizeChecksCancelledIsNotFailing(t *testing.T) {
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build-and-test", "lint"}}
	cancelled := func(name string, id int64) githubinbound.Check {
		return githubinbound.Check{CheckName: name, GitHubID: id, Status: "completed", Conclusion: "cancelled", UpdatedAt: "2026-10-18T10:00:06Z"}
	}
	for _, tt := range []struct {
		name     string
		reported []githubinbound.Check
		state    string
		rows     map[string]string
	}{
		{"only cancelled", []githubinbound.Check{cancelled("build-and-test", 1), cancelled("lint", 2)},
			"missing", map[string]string{"build-and-test": CheckMissing, "lint": CheckMissing}},
		{"cancelled under a running run", []githubinbound.Check{
			cancelled("build-and-test", 1), cancelled("lint", 2),
			{CheckName: "build-and-test", GitHubID: 3, Status: "in_progress", UpdatedAt: "2026-10-18T10:00:05Z"},
			{CheckName: "lint", GitHubID: 4, Status: "queued", UpdatedAt: "2026-10-18T10:00:05Z"},
		}, "pending", map[string]string{"build-and-test": CheckRunning, "lint": CheckRunning}},
		{"one cancelled, one running", []githubinbound.Check{
			cancelled("build-and-test", 1),
			{CheckName: "lint", GitHubID: 4, Status: "in_progress"},
		}, "pending", map[string]string{"build-and-test": CheckMissing, "lint": CheckRunning}},
		{"cancelled under a newer success", []githubinbound.Check{
			cancelled("build-and-test", 1), cancelled("lint", 2),
			{CheckName: "build-and-test", GitHubID: 3, Status: "completed", Conclusion: "success"},
			{CheckName: "lint", GitHubID: 4, Status: "completed", Conclusion: "success"},
		}, "success", map[string]string{"build-and-test": CheckPassing, "lint": CheckPassing}},
		{"cancelled under a newer failure", []githubinbound.Check{
			cancelled("build-and-test", 1), cancelled("lint", 2),
			{CheckName: "build-and-test", GitHubID: 3, Status: "completed", Conclusion: "failure"},
			{CheckName: "lint", GitHubID: 4, Status: "completed", Conclusion: "success"},
		}, "failure", map[string]string{"build-and-test": CheckFailing, "lint": CheckPassing}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := SummarizeChecks(policy, checkpolicy.Evaluate(policy, githubinbound.Neutral(tt.reported)), githubinbound.Neutral(tt.reported))
			if got.State != tt.state {
				t.Errorf("state = %q; want %q", got.State, tt.state)
			}
			rows := map[string]string{}
			for _, r := range got.Required {
				rows[r.Name] = r.State
			}
			if !reflect.DeepEqual(rows, tt.rows) {
				t.Errorf("rows = %v; want %v", rows, tt.rows)
			}
		})
	}
}

func TestSummarizeChecksNoPolicyListsEveryCheckAsOptional(t *testing.T) {
	reported := []githubinbound.Check{{CheckName: "build", Status: "completed", Conclusion: "success"}}
	got := SummarizeChecks(checkpolicy.Policy{}, checkpolicy.Result{State: checkpolicy.StateDisabled}, githubinbound.Neutral(reported))
	if got.State != "disabled" || len(got.Required) != 0 || len(got.Optional) != 1 {
		t.Fatalf("SummarizeChecks = %+v", got)
	}
}

func TestChecksKeyCoversPassingAndOptionalRows(t *testing.T) {
	a := &Checks{State: "success", Required: []CheckRow{{Name: "build", State: CheckPassing}}, Optional: []CheckRow{}}
	b := &Checks{State: "success", Required: []CheckRow{{Name: "build", State: CheckPassing}}, Optional: []CheckRow{{Name: "lint", State: CheckRunning}}}
	if a.Key() == b.Key() {
		t.Fatal("an optional check reporting must change the key")
	}
	var none *Checks
	if none.Key() != "" {
		t.Fatal("nil Checks key")
	}
}

// A required name pinned to a connector kind is one row named as the
// policy writes it, read only from that kind; another kind's check of the
// same name is listed as optional.
func TestSummarizeChecksPinned(t *testing.T) {
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"buildkite:deploy"}}
	reported := []checks.Check{
		{Integration: "github", Kind: "github", CheckName: "deploy", Outcome: checks.OutcomeFail, URL: "https://github.example/run"},
		{Integration: "01BK", Kind: "buildkite", CheckName: "deploy", Outcome: checks.OutcomePass, URL: "https://buildkite.example/build/3"},
	}
	got := SummarizeChecks(policy, checkpolicy.Evaluate(policy, reported), reported)
	if got.State != "success" || len(got.Required) != 1 || got.Required[0] != (CheckRow{Name: "buildkite:deploy", State: CheckPassing, URL: "https://buildkite.example/build/3"}) {
		t.Fatalf("required = %+v (state %s)", got.Required, got.State)
	}
	// github's deploy is claimed by no required name; it is listed once,
	// as optional, from its own report alone.
	if len(got.Optional) != 1 || got.Optional[0] != (CheckRow{Name: "deploy", State: CheckFailing, URL: "https://github.example/run"}) {
		t.Fatalf("optional = %+v", got.Optional)
	}
}

// A fork's check runs never answer for a required check, but the bar
// still shows what they reported, as other checks: a fork's pass of a
// required name leaves the required row missing and lists the pass among
// the optional ones.
func TestSummarizeChecksShowsForkRunsAsOptional(t *testing.T) {
	policy := checkpolicy.Policy{Enabled: true, Required: []string{"build"}}
	reported := githubinbound.Neutral([]githubinbound.Check{
		{CheckName: "build", Status: "completed", Conclusion: "success", FromFork: true},
		{CheckName: "lint", Status: "completed", Conclusion: "failure", FromFork: true},
	})
	got := SummarizeChecks(policy, checkpolicy.Evaluate(policy, reported), reported)
	want := &Checks{
		State:    "missing",
		Required: []CheckRow{{Name: "build", State: CheckMissing}},
		Optional: []CheckRow{{Name: "lint", State: CheckFailing}, {Name: "build", State: CheckPassing}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SummarizeChecks = %+v\nwant %+v", got, want)
	}
}
