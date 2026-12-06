package httpapi

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// findingsPolicy is main's policy.star in the findings tests: triage-bot
// runs security on each review.
const findingsPolicy = "def review(r):\n    return [check(\"security\", by = \"triage-bot\", per = \"review\")]\n"

func TestFindingDismissalsAPI(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	c.srv.WithFindingDismissals(findings.NewStore(c.db, c.db))
	ctx := context.Background()
	bare := registeredBare(t, c.srv, "tester", "demo")
	seed, _, _, _ := seedTwoCommits(t, bare)
	base := commitFile(t, bare, seed, ".gitstack/policy.star", findingsPolicy)
	mustUpdateRef(t, bare, "refs/heads/main", base)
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
	// main's policy.star blocks on a high finding nobody dismissed: the
	// list marks it blocking, as the aggregate's findings are.
	mustUpdateRef(t, bare, "refs/heads/main", commitFile(t, bare, base, policyscript.Path, `
def review(r):
    reqs = [check("security", by = "triage-bot", per = "review")]
    for f in r.checks["security"].findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path))
    return reqs
`))
	status, got := c.do(t, "GET", "dev2-token", path+"R1/findings", nil)
	if list, _ := got["findings"].([]any); status != 200 || len(list) != 2 ||
		list[0].(map[string]any)["blocking"] != true || list[1].(map[string]any)["blocking"] != nil {
		t.Fatalf("findings before a dismissal = %d %v", status, got)
	}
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

	status, got = c.do(t, "POST", "test-token", path+"R1/findings/dismiss", body)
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
		f["dismissed"] != true || f["dismissed_by"] != "tester" || f["dismissed_as"] != "false_positive" || f["line"] != float64(3) ||
		f["blocking"] != nil {
		t.Fatalf("first finding = %v", f)
	}
	dismissed := func(sha string) (bool, bool) {
		t.Helper()
		read, err := c.srv.ReviewCheckResults(ctx, rec, "R1", sha, func() reviewpolicy.CheckPins {
			return reviewpolicy.CheckPins{"security": {"triage-bot"}}
		}, nil)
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

// A review whose own policy.star asks another builder for the base's check
// (an advisory check, decision 17) never replaces the base builder's
// result: r.checks and the findings list read triage-bot's, and gha's
// newer findings follow, marked advisory.
func TestAdvisoryCheckNeverReplacesTheBaseResult(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	c.srv.WithFindingDismissals(findings.NewStore(c.db, c.db))
	ctx := context.Background()
	bare := registeredBare(t, c.srv, "tester", "demo")
	seed, _, _, _ := seedTwoCommits(t, bare)
	base := commitFile(t, bare, seed, ".gitstack/policy.star", findingsPolicy)
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFiles(t, bare, base, map[string]string{
		"db/q.go": "package db\n\nfunc q(in string) { run(\"SELECT \" + in) }\n",
		".gitstack/policy.star": "def review(r):\n    return [check(\"security\", by = \"triage-bot\", per = \"review\"), " +
			"check(\"security\", by = \"gha\", per = \"review\")]\n",
	})
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{ReviewID: "R1", Repo: "tester/demo", BranchName: "feat-R1",
		BaseBranch: "main", PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash", CreatedAt: "2026-12-05T10:00:00Z",
		AuthorULID: testerULID(t, c.srv), Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, BaseSHA: base,
			CommitSHAs: []string{tip}, CreatedAt: "2026-12-05T10:01:00Z"}}}, ""); err != nil {
		t.Fatal(err)
	}
	bot, _ := webhookBuilder(t, c, "triage-bot")
	gha, _ := webhookBuilder(t, c, "gha")
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	report := func(builder string, f checks.Finding, outcome checks.Outcome) {
		t.Helper()
		req, err := c.srv.RequestChecks(ctx, rec, builder, connect.Target{Kind: connect.TargetReview, Review: "R1", SHA: tip, Stack: "feat-R1"},
			[]connect.CheckSpec{{Name: "security"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.srv.checkResults().RecordResult(ctx, checks.Result{RequestID: req.ID, CheckName: "security", RepoID: rec.ID,
			IntegrationID: builder, CommitSHA: tip, Outcome: outcome, Findings: []checks.Finding{f}}); err != nil {
			t.Fatal(err)
		}
	}
	report(bot, checks.Finding{Key: "sqli:db/q.go", Severity: "high", Path: "db/q.go", Line: 3, Message: "Query from input"}, checks.OutcomeFail)
	report(gha, checks.Finding{Key: "style", Severity: "low", Message: "Long line"}, checks.OutcomePass)

	loaded, err := c.srv.reviews.Review(ctx, repoID(rec), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if adv := c.srv.AdvisoryChecks(ctx, rec, &loaded.Review); len(adv) != 1 || adv[0].Builder != "gha" {
		t.Fatalf("advisory checks = %+v; want security by gha", adv)
	}
	f, err := c.srv.loadPolicyFile(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	fns := c.srv.reviewScriptFuncs(ctx, rec, f, &loaded.Review, func() []string { return nil }, c.srv.onceTouches(ctx, rec, &loaded.Review))
	read, err := c.srv.ScriptCheckReader(ctx, rec, &loaded.Review)(fns.Pins)
	if err != nil {
		t.Fatal(err)
	}
	if got := read["security"]; got.Outcome != "fail" || len(got.Findings) != 1 || got.Findings[0].Key != "sqli:db/q.go" {
		t.Fatalf("r.checks[security] = %+v; want triage-bot's failing result", got)
	}

	status, got := c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/reviews/R1/findings", nil)
	list, _ := got["findings"].([]any)
	if status != 200 || len(list) != 2 {
		t.Fatalf("findings = %d %v", status, got)
	}
	first, _ := list[0].(map[string]any)
	second, _ := list[1].(map[string]any)
	if first["key"] != "sqli:db/q.go" || first["builder"] != "triage-bot" || first["advisory"] != nil {
		t.Fatalf("first finding = %v; want triage-bot's, not advisory", first)
	}
	if second["key"] != "style" || second["builder"] != "gha" || second["advisory"] != true {
		t.Fatalf("second finding = %v; want gha's, marked advisory", second)
	}
}

// A review that adds the repo's first policy.star lists its own checks'
// findings, marked advisory and never blocking: the base has no script to
// judge it by.
func TestFirstPolicyStarListsAdvisoryFindings(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	c.srv.WithFindingDismissals(findings.NewStore(c.db, c.db))
	ctx := context.Background()
	bare := registeredBare(t, c.srv, "tester", "demo")
	base, _, _, _ := seedTwoCommits(t, bare)
	tip := commitFiles(t, bare, base, map[string]string{
		".gitstack/policy.star": "def review(r):\n    return [check(\"security\", by = \"gha\", per = \"review\")]\n",
	})
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{ReviewID: "R1", Repo: "tester/demo", BranchName: "feat-R1",
		BaseBranch: "main", PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash", CreatedAt: "2026-12-05T10:00:00Z",
		AuthorULID: testerULID(t, c.srv), Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip, BaseSHA: base,
			CommitSHAs: []string{tip}, CreatedAt: "2026-12-05T10:01:00Z"}}}, ""); err != nil {
		t.Fatal(err)
	}
	gha, _ := webhookBuilder(t, c, "gha")
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	req, err := c.srv.RequestChecks(ctx, rec, gha, connect.Target{Kind: connect.TargetReview, Review: "R1", SHA: tip, Stack: "feat-R1"},
		[]connect.CheckSpec{{Name: "security"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.srv.checkResults().RecordResult(ctx, checks.Result{RequestID: req.ID, CheckName: "security", RepoID: rec.ID,
		IntegrationID: gha, CommitSHA: tip, Outcome: checks.OutcomeFail,
		Findings: []checks.Finding{{Key: "style", Severity: "high", Message: "Long line"}}}); err != nil {
		t.Fatal(err)
	}

	status, got := c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/reviews/R1/findings", nil)
	list, _ := got["findings"].([]any)
	if status != 200 || len(list) != 1 {
		t.Fatalf("findings = %d %v; want gha's one finding", status, got)
	}
	if f, _ := list[0].(map[string]any); f["key"] != "style" || f["advisory"] != true || f["blocking"] == true {
		t.Fatalf("finding = %v; want it advisory and not blocking", f)
	}
}
