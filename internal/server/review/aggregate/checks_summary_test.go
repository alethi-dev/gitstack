package aggregate

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// A row carries the summary of the report that decided it.
func TestCheckRowSummary(t *testing.T) {
	p := checkpolicy.Policy{Enabled: true, Required: []string{"test"}}
	got := SummarizeChecks(p, checkpolicy.Result{State: checkpolicy.StateFailure}, []checks.Check{
		{Integration: "a", Kind: "webhook", CheckName: "test", Outcome: checks.OutcomePass, Summary: "340 passed"},
		{Integration: "b", Kind: "buildkite", CheckName: "test", Outcome: checks.OutcomeFail, Summary: "12 failed", URL: "https://bk/1"},
	})
	if r := got.Required[0]; r.State != CheckFailing || r.Summary != "12 failed" || r.URL != "https://bk/1" {
		t.Fatalf("row = %+v; want the failing report's summary and link", r)
	}
}
