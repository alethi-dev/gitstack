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

// A landed check's row names the reviewed tip its result ran on and that
// tip's review when the land carried it there (checkpolicy.Row's
// CarriedFrom), and the change moves the checks' key.
func TestCheckRowCarriedFrom(t *testing.T) {
	spec := checkpolicy.Spec{Name: "build", Landed: true}
	p := checkpolicy.Policy{Enabled: true, Required: []string{"build"}, Specs: []checkpolicy.Spec{spec}}
	row := checkpolicy.Row{Spec: spec, Label: "build", State: checkpolicy.RowPassing, CarriedFrom: "t2", CarriedReview: "R2"}
	got := SummarizeChecks(p, checkpolicy.Result{State: checkpolicy.StateSuccess, Requested: true, Rows: []checkpolicy.Row{row}}, nil)
	if r := got.Required[0]; r.State != CheckPassing || r.CarriedFrom != "t2" || r.CarriedReview != "R2" {
		t.Fatalf("row = %+v; want passing, carried from R2's t2", r)
	}
	row.CarriedFrom = ""
	own := SummarizeChecks(p, checkpolicy.Result{State: checkpolicy.StateSuccess, Requested: true, Rows: []checkpolicy.Row{row}}, nil)
	if got.Key() == own.Key() {
		t.Fatalf("Key() = %q for both; want carried_from in it", got.Key())
	}
}
