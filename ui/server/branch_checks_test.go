package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
)

func TestBranchChecksView(t *testing.T) {
	v := branchChecksView([]checks.Check{
		{Integration: "github", Kind: "github", CheckName: "lint", Outcome: checks.OutcomePass},
		{Integration: "01BK", Kind: "buildkite", CheckName: "api/test", Outcome: checks.OutcomeRunning, Summary: "3 of 9"},
		{Integration: "01BK", Kind: "buildkite", CheckName: "api", Outcome: checks.OutcomeFail, URL: "https://bk/1"},
	}, "/acme/api?checks=open")
	if v.State != "failure" || v.ListURL != "/acme/api?checks=open" || len(v.Checks) != 3 {
		t.Fatalf("view = %+v", v)
	}
	if v.Checks[0].Name != "buildkite:api" || v.Checks[1].Name != "buildkite:api/test" || v.Checks[1].Summary != "3 of 9" || v.Checks[2].Name != "lint" {
		t.Fatalf("order = %+v; want failing, running, then the rest, kinds pinned except GitHub", v.Checks)
	}
	if got := branchChecksView(nil, ""); got.State != "" || len(got.Checks) != 0 {
		t.Fatalf("no checks = %+v", got)
	}
}
