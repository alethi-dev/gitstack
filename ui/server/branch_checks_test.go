package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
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

type fakePolicyBroken map[string]pushpolicy.Evaluation

func (f fakePolicyBroken) BrokenBases(_ context.Context, ids []string) (map[string]pushpolicy.Evaluation, error) {
	out := map[string]pushpolicy.Evaluation{}
	for _, id := range ids {
		if e, ok := f[id]; ok {
			out[id] = e
		}
	}
	return out, nil
}

func TestPolicyBrokenData(t *testing.T) {
	broken := pushpolicy.Evaluation{RepoID: "01API", Commit: "c0ffee", PolicySHA: "abc123", ReviewID: "R9",
		Broken: pushpolicy.Broken{Error: ".gitstack/policy.star:5:29: unknown binary op", Pos: "5:29", Line: "    return x + None"}}
	s := &Server{opts: Options{PolicyBroken: fakePolicyBroken{"01API": broken}}}
	got := s.repoHomePolicyBroken(context.Background(), &registry.Repo{ID: "01API", Namespace: "acme", Name: "api"})
	want := views.PolicyBroken{Error: broken.Broken.Error, Line: 5, Source: "    return x + None", SHA: "c0ffee",
		FileURL: "/acme/api/blob/abc123/.gitstack/policy.star#L5", ReviewID: "R9", ReviewURL: "/acme/api/reviews/R9",
		ListURL: "/acme/api?checks=open"}
	if got == nil || *got != want {
		t.Fatalf("repo home = %+v, want %+v", got, want)
	}
	if got := s.repoHomePolicyBroken(context.Background(), &registry.Repo{ID: "01WEB", Namespace: "acme", Name: "web"}); got != nil {
		t.Fatalf("a fine base = %+v", got)
	}

	list := views.DashboardRepoList{Rows: []views.DashboardRepoRow{{Namespace: "acme", Name: "api"}, {Namespace: "acme", Name: "web"}}}
	s.dashboardPolicyBroken(context.Background(), &list, []registry.Repo{{ID: "01API", Namespace: "acme", Name: "api"}, {ID: "01WEB", Namespace: "acme", Name: "web"}})
	if list.Rows[0].PolicyBroken == nil || list.Rows[0].PolicyBroken.ReviewURL != "/acme/api/reviews/R9" || list.Rows[1].PolicyBroken != nil {
		t.Fatalf("dashboard rows = %+v", list.Rows)
	}
}
