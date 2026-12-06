package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func brokenPolicy() *views.PolicyBroken {
	return &views.PolicyBroken{Error: `.gitstack/policy.star:25:20: check: unexpected keyword argument "on_fail_after"`,
		Line: 25, Source: `    return [check("e2e", on_fail_after = "revert")]`, SHA: "4c2e91a7d0",
		FileURL: "/acme/api/blob/4c2e91a7d0/.gitstack/policy.star#L25", ReviewID: "R12", ReviewURL: "/acme/api/reviews/R12",
		ListURL: "/acme/api?checks=open"}
}

// assertNeutral fails when policy broken is drawn red or green: it is
// neither a failure nor a pass.
func assertNeutral(t *testing.T, html string) {
	t.Helper()
	for _, c := range []string{"text-console-del", "text-console-add"} {
		if strings.Contains(html, c) {
			t.Errorf("policy broken carries %s:\n%s", c, html)
		}
	}
}

func TestRepoBranchChecksPolicyBroken(t *testing.T) {
	var buf bytes.Buffer
	c := views.BranchChecks{PolicyBroken: brokenPolicy()}
	if err := views.RepoBranchChecks(c).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	assertNeutral(t, buf.String())
	box := htmltest.Parse(t, buf.String()).One(`details[data-branch-checks="policy-broken"]`)
	box.AssertText(`summary[data-policy-broken]`, "Policy broken")
	box.Assert(`summary svg`)
	detail := box.One(`[data-policy-broken-detail]`)
	detail.AssertText(`[data-policy-broken-error]`, brokenPolicy().Error)
	if got := detail.One(`[data-policy-broken-line]`).Text(); !strings.Contains(got, "25") || !strings.Contains(got, "on_fail_after") {
		t.Errorf("failing line = %q", got)
	}
	if got := detail.Text(); !strings.Contains(got, "Nothing ran on 4c2e91a and nothing reverts it.") {
		t.Errorf("detail = %q", got)
	}
	detail.AssertText(`a[data-policy-broken-file][href="/acme/api/blob/4c2e91a7d0/.gitstack/policy.star#L25"]`, ".gitstack/policy.star:25")
	detail.AssertText(`a[data-policy-broken-review][href="/acme/api/reviews/R12"]`, "Landed in R12")

	// The tip's checks, when some ran anyway, list under it.
	c.Checks = []views.BranchCheck{{Name: "lint", Outcome: "pass"}}
	buf.Reset()
	_ = views.RepoBranchChecks(c).Render(context.Background(), &buf)
	htmltest.Parse(t, buf.String()).Assert(`details[data-branch-checks="policy-broken"] li[data-branch-check="pass"]`)
}

func TestDashboardPolicyBroken(t *testing.T) {
	list := views.DashboardRepoList{BaseURL: "/acme", Page: 1, TotalPages: 1, Total: 1, From: 1, To: 1,
		Rows: []views.DashboardRepoRow{{Namespace: "acme", Name: "api", URL: "/acme/api", Visibility: "private", PolicyBroken: brokenPolicy(),
			Checks: views.BranchChecks{State: "failure", ListURL: "/acme/api?checks=open", Checks: []views.BranchCheck{{Name: "ci", Outcome: "fail"}}}}}}
	var buf bytes.Buffer
	if err := views.DashboardReposFragment(list).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	row := htmltest.Parse(t, buf.String()).One(`[data-dashboard-repo="acme/api"]`)
	row.AssertText(`a[data-dashboard-policy-broken][href="/acme/api?checks=open"]`, "Policy broken")
	row.AssertNone(`[data-dashboard-checks]`)
	assertNeutral(t, row.One(`a[data-dashboard-policy-broken]`).HTML())
}

func TestRepoHomePolicyBrokenBanner(t *testing.T) {
	data := views.RepoHomeData{Namespace: "acme", Name: "api", ReadmeBranch: "main", PrimaryBranch: "main", DefaultBase: "main",
		PolicyBroken: brokenPolicy(),
		BranchGroups: []views.RepoHomeBranchGroup{{BranchName: "main", BranchURL: "/acme/api?branch=main", Selected: true, IsDefault: true}}}
	// Only the repo's owners get the banner.
	parseRepoHome(t, data).AssertNone(`[data-testid="policy-broken-banner"]`)
	data.CanManageAccess = true
	banner := parseRepoHome(t, data).One(`details[data-testid="policy-broken-banner"]:not([open])`)
	if got := banner.One(`summary`).Text(); !strings.Contains(got, "Policy broken") || !strings.Contains(got, "main") {
		t.Errorf("banner summary = %q", got)
	}
	banner.Assert(`[data-policy-broken-detail] a[data-policy-broken-review][href="/acme/api/reviews/R12"]`)
	assertNeutral(t, banner.HTML())
}
