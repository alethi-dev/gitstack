package httpapi

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestFindingDismissalsAPI(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	c.srv.WithFindingDismissals(findings.NewStore(c.db, c.db))
	ctx := context.Background()
	bare := registeredBare(t, c.srv, "tester", "demo")
	base, _, _, _ := seedTwoCommits(t, bare)
	tip := commitFile(t, bare, base, "db/q.go", "package db\n\nfunc q(in string) { run(\"SELECT \" + in) }\n")
	save := func(id, status, tip string) {
		t.Helper()
		if _, err := storetest.SaveReview(ctx, bare, &store.Review{ReviewID: id, Repo: "tester/demo", BranchName: "feat-" + id,
			BaseBranch: "main", PositionInStack: 1, Status: status, DefaultMergeKind: "squash", CreatedAt: "2026-12-05T10:00:00Z",
			AuthorULID: testerULID(t, c.srv), Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, BaseSHA: base,
				CommitSHAs: []string{tip}, CreatedAt: "2026-12-05T10:01:00Z"}}}, ""); err != nil {
			t.Fatal(err)
		}
	}
	save("R1", store.StatusOpen, tip)
	save("R2", store.StatusLanded, tip)
	id, _ := webhookBuilder(t, c, "triage-bot")
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")

	// The builder reports two findings on R1's tip: one on line 3, one
	// on no line.
	report := func(sha string, line int, keep ...string) {
		t.Helper()
		req, err := c.srv.RequestChecks(ctx, rec, id, connect.Target{Kind: connect.TargetReview, Review: "R1", SHA: sha, Stack: "feat-R1"},
			[]connect.CheckSpec{{Name: "security"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.srv.checkResults().RecordResult(ctx, checks.Result{RequestID: req.ID, CheckName: "security", RepoID: rec.ID,
			IntegrationID: id, CommitSHA: sha, Outcome: checks.OutcomeFail, Findings: keepFindings([]checks.Finding{
				{Key: "sqli:db/q.go", Severity: "high", Path: "db/q.go", Line: line, Message: "Query from input"},
				{Key: "deps", Severity: "low", Message: "Old dependency"}}, keep)}); err != nil {
			t.Fatal(err)
		}
	}
	report(tip, 3)

	const path = "/api/v1/repos/tester/demo/reviews/"
	body := map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go", "as": "false_positive", "reason": "Input is an enum"}
	// A reader cannot dismiss; a writer needs a reason, a builder and a
	// finding that exist, and an open review.
	if status, _ := c.do(t, "POST", "dev2-token", path+"R1/findings/dismiss", body); status != 403 {
		t.Fatalf("reader dismiss = %d, want 403", status)
	}
	for _, tc := range []struct {
		review string
		body   map[string]any
		status int
		code   string
	}{
		{"R1", map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go", "reason": "r"}, 422, "invalid_preset"},
		{"R1", map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go", "as": "wontfix"}, 422, "invalid_preset"},
		{"R1", map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go", "as": "accepted_risk", "reason": strings.Repeat("x", 301)}, 422, "invalid_reason"},
		{"R1", map[string]any{"builder": "nobody", "check": "security", "key": "k", "as": "accepted_risk"}, 404, "unknown_builder"},
		{"R1", map[string]any{"builder": "triage-bot", "check": "security", "key": "nope", "as": "accepted_risk"}, 404, "unknown_finding"},
		{"R2", body, 409, "review_closed"},
		{"R9", body, 404, "unknown_review_id"},
		{"R1", map[string]any{"builder": "triage-bot", "check": "security"}, 400, "bad_request"},
	} {
		status, got := c.do(t, "POST", "test-token", path+tc.review+"/findings/dismiss", tc.body)
		if errObj, _ := got["error"].(map[string]any); status != tc.status || errObj["code"] != tc.code {
			t.Errorf("dismiss %s %v = %d %v, want %d %s", tc.review, tc.body, status, got, tc.status, tc.code)
		}
	}

	status, got := c.do(t, "POST", "test-token", path+"R1/findings/dismiss", body)
	d, _ := got["dismissal"].(map[string]any)
	if status != 200 || d["by"] != "tester" || d["patchset"] != float64(1) || d["reason"] != "Input is an enum" || d["builder"] != "triage-bot" ||
		d["as"] != "false_positive" {
		t.Fatalf("dismiss = %d %v", status, got)
	}
	if status, got := c.do(t, "POST", "test-token", path+"R1/findings/dismiss",
		map[string]any{"builder": "triage-bot", "check": "security", "key": "deps", "as": "accepted_risk"}); status != 200 {
		t.Fatalf("dismiss with no line = %d %v", status, got)
	}
	status, got = c.do(t, "GET", "dev2-token", path+"R1/findings/dismissals", nil)
	if list, _ := got["dismissals"].([]any); status != 200 || len(list) != 2 {
		t.Fatalf("list = %d %v", status, got)
	}
	// The review page's list: every finding, with its builder and who
	// dismissed it, high first.
	status, got = c.do(t, "GET", "dev2-token", path+"R1/findings", nil)
	list, _ := got["findings"].([]any)
	if status != 200 || len(list) != 2 {
		t.Fatalf("findings = %d %v", status, got)
	}
	if f, _ := list[0].(map[string]any); f["key"] != "sqli:db/q.go" || f["builder"] != "triage-bot" || f["check"] != "security" ||
		f["dismissed"] != true || f["dismissed_by"] != "tester" || f["dismissed_as"] != "false_positive" || f["line"] != float64(3) {
		t.Fatalf("first finding = %v", f)
	}
	dismissed := func(sha string) (bool, bool) {
		t.Helper()
		read, err := c.srv.ReviewCheckResults(ctx, rec, "R1", sha, nil)
		if err != nil {
			t.Fatal(err)
		}
		fs := read["security"].Findings
		if len(fs) != 2 {
			t.Fatalf("findings at %s = %+v", sha, read)
		}
		return fs[0].Dismissed, fs[1].Dismissed
	}
	if line, noLine := dismissed(tip); !line || !noLine {
		t.Fatalf("at the dismissed tip: %v %v", line, noLine)
	}
	// A push that leaves the flagged line alone (here it moves down a
	// line) keeps the dismissal; one that changes it reopens the finding.
	moved := commitFile(t, bare, tip, "db/q.go", "package db\n\n// q runs a query.\nfunc q(in string) { run(\"SELECT \" + in) }\n")
	report(moved, 4)
	if line, _ := dismissed(moved); !line {
		t.Fatal("an unchanged line reopened")
	}
	fixed := commitFile(t, bare, moved, "db/q.go", "package db\n\n// q runs a query.\nfunc q(in string) { run(\"SELECT \" + quote(in)) }\n")
	report(fixed, 4)
	if line, noLine := dismissed(fixed); line || !noLine {
		t.Fatalf("after the line changed: %v %v", line, noLine)
	}

	undo := map[string]any{"builder": "triage-bot", "check": "security", "key": "sqli:db/q.go"}
	if status, _ := c.do(t, "POST", "test-token", path+"R1/findings/undismiss", undo); status != 204 {
		t.Fatalf("undismiss = %d", status)
	}
	if status, _ := c.do(t, "POST", "test-token", path+"R1/findings/undismiss", undo); status != 404 {
		t.Fatalf("second undismiss = %d, want 404", status)
	}

	// A finding the check's latest report no longer has can't be
	// dismissed, though an older report had it.
	if status, _ := c.do(t, "POST", "test-token", path+"R1/findings/undismiss",
		map[string]any{"builder": "triage-bot", "check": "security", "key": "deps"}); status != 204 {
		t.Fatalf("undismiss deps = %d", status)
	}
	report(fixed, 4, "sqli:db/q.go")
	status, got = c.do(t, "POST", "test-token", path+"R1/findings/dismiss",
		map[string]any{"builder": "triage-bot", "check": "security", "key": "deps", "as": "accepted_risk"})
	if errObj, _ := got["error"].(map[string]any); status != 409 || errObj["code"] != "finding_gone" {
		t.Fatalf("dismiss a finding gone from the latest report = %d %v", status, got)
	}
}

// keepFindings is fs with only the keys in keep, or all of fs for none.
func keepFindings(fs []checks.Finding, keep []string) []checks.Finding {
	if len(keep) == 0 {
		return fs
	}
	var out []checks.Finding
	for _, f := range fs {
		if slices.Contains(keep, f.Key) {
			out = append(out, f)
		}
	}
	return out
}
