package views_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestRepoBranchChecks(t *testing.T) {
	c := views.BranchChecks{State: "failure", ListURL: "/dev/api?checks=open", Checks: []views.BranchCheck{
		{Name: "buildkite:api/test", Outcome: "fail", URL: "https://buildkite.com/acme/api/builds/7", Summary: "<b>12 failed</b>"},
		{Name: "lint", Outcome: "pass"},
	}}
	var buf bytes.Buffer
	if err := views.RepoBranchChecks(c).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	doc := htmltest.Parse(t, buf.String())
	box := doc.One(`details[data-branch-checks="failure"]`)
	if box.Has(`details[open]`) || strings.Contains(buf.String(), " open") {
		t.Error("the list renders open without being asked")
	}
	if got := box.One(`summary`).Attr("aria-label"); got != "2 checks, failing" {
		t.Errorf("summary label = %q", got)
	}
	fail := box.One(`li[data-branch-check="fail"]`)
	if fail.One(`a[href="https://buildkite.com/acme/api/builds/7"]`).Text() != "buildkite:api/test" {
		t.Error("the failing check does not link its run")
	}
	// The summary is text, never markup.
	if got := fail.One(`[data-check-summary]`).Text(); got != "<b>12 failed</b>" || strings.Contains(buf.String(), "<b>12") {
		t.Errorf("summary = %q; want it escaped", got)
	}
	if box.One(`li[data-branch-check="pass"]`).Has(`a`) {
		t.Error("a check with no URL renders a link")
	}

	c.Open = true
	buf.Reset()
	_ = views.RepoBranchChecks(c).Render(context.Background(), &buf)
	if !htmltest.Parse(t, buf.String()).Has(`details[open][data-branch-checks]`) {
		t.Error("Open does not open the list")
	}

	// A land's checks carried from the reviewed tip name that tip.
	carried := views.BranchChecks{State: "success", CarriedFrom: "7bbbbbbbbbbbbbbbbbbb", Checks: []views.BranchCheck{{Name: "lint", Outcome: "pass"}}}
	buf.Reset()
	_ = views.RepoBranchChecks(carried).Render(context.Background(), &buf)
	if got := htmltest.Parse(t, buf.String()).One(`summary`).Attr("aria-label"); got != "1 check, passing on reviewed tip 7bbbbbb" {
		t.Errorf("carried summary label = %q", got)
	}

	buf.Reset()
	_ = views.RepoBranchChecks(views.BranchChecks{}).Render(context.Background(), &buf)
	if strings.TrimSpace(buf.String()) != "" {
		t.Errorf("no checks renders %q", buf.String())
	}
}

func TestDashboardBranchChecks(t *testing.T) {
	list := views.DashboardRepoList{BaseURL: "/dev", Page: 1, TotalPages: 1, Total: 1, From: 1, To: 1,
		Rows: []views.DashboardRepoRow{{Namespace: "dev", Name: "api", URL: "/dev/api", Visibility: "private",
			Checks: views.BranchChecks{State: "success", ListURL: "/dev/api?checks=open", Checks: []views.BranchCheck{{Name: "ci", Outcome: "pass"}}}}}}
	var buf bytes.Buffer
	if err := views.DashboardReposFragment(list).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	a := htmltest.Parse(t, buf.String()).One(`[data-dashboard-repo="dev/api"] a[data-dashboard-checks="success"]`)
	if a.Attr("href") != "/dev/api?checks=open" || a.Attr("aria-label") != "Default branch: 1 check, passing" {
		t.Errorf("status link = %q %q", a.Attr("href"), a.Attr("aria-label"))
	}
}
