package findings_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func TestDismissFillAndUndismiss(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := repotest.ID("acme", "site")
	if err := q.InsertRepo(ctx, db.InsertRepoParams{ID: repoID, Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-12-05T00:00:00Z", Visibility: "private", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertIntegration(ctx, db.InsertIntegrationParams{ID: "01BOT", RepoID: repoID, Kind: "webhook", Job: "ci", RemoteID: "x",
		SettingsJSON: "{}", SecretsSealed: []byte{0}, CreatedAt: "2026-12-05T00:00:00Z", Name: "triage-bot", TimeoutSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	s := findings.NewStore(sqlDB, sqlDB).WithClock(func() time.Time { return now })
	k := findings.Key{RepoID: repoID, ReviewID: "R7", IntegrationID: "01BOT", Check: "security", Finding: "sqli:db/q.go:9f2c"}

	for _, as := range []string{"", "wontfix"} {
		if _, err := s.Dismiss(ctx, findings.Dismissal{Key: k, By: "01DANA", As: as, Reason: "r"}); !errors.Is(err, findings.ErrNoPreset) {
			t.Fatalf("preset %q = %v", as, err)
		}
	}
	d, err := s.Dismiss(ctx, findings.Dismissal{Key: k, By: "01DANA", Agent: true, As: findings.FalsePositive,
		Reason: "Input is an enum\n" + strings.Repeat("x", 400), Patchset: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Reason) > findings.MaxReason || strings.Contains(d.Reason, "\n") {
		t.Fatalf("reason = %q", d.Reason)
	}
	ds, err := s.ForReview(ctx, repoID, "R7")
	if err != nil || len(ds) != 1 || ds[0].By != "01DANA" || !ds[0].Agent || ds[0].As != findings.FalsePositive || ds[0].Patchset != 2 || !ds[0].At.Equal(now) {
		t.Fatalf("for review = %+v %v", ds, err)
	}
	if other, _ := s.ForReview(ctx, repoID, "R8"); len(other) != 0 {
		t.Fatalf("another review's = %+v", other)
	}

	// A dismissal of a flagged line remembers the line's text.
	lineKey := k
	lineKey.Finding = "xss:web/a.go:1"
	// The reason is optional.
	if _, err := s.Dismiss(ctx, findings.Dismissal{Key: lineKey, By: "01DANA", As: findings.FixedElsewhere, Patchset: 2,
		LineFingerprint: findings.Fingerprint("web/a.go", "\tw.Write(body)\r")}); err != nil {
		t.Fatal(err)
	}
	ds, _ = s.ForReview(ctx, repoID, "R7")
	if len(ds) != 2 || ds[1].LineFingerprint != findings.Fingerprint("web/a.go", "\tw.Write(body)") {
		t.Fatalf("dismissals = %+v", ds)
	}

	idx := findings.NewIndex(ds)
	fs := []checks.Finding{{Key: "sqli:db/q.go:9f2c", Severity: "high", Message: "Query from input"}, {Key: "other", Severity: "low", Message: "m"},
		{Key: "xss:web/a.go:1", Severity: "medium", Path: "web/a.go", Line: 12, Message: "Unescaped write"}}
	handle := func(ulid string) string { return map[string]string{"01DANA": "dana"}[ulid] }
	same := func(path string, line int) (string, bool) { return "\tw.Write(body)", path == "web/a.go" && line == 12 }
	got := findings.Fill(fs, idx, "01BOT", "security", handle, same)
	if !got[0].Dismissed || got[0].DismissedBy.Handle != "dana" || !got[0].DismissedBy.Agent || got[0].DismissedReason != d.Reason ||
		got[0].DismissedAs != findings.FalsePositive || got[1].Dismissed || !got[2].Dismissed || got[2].DismissedAs != findings.FixedElsewhere ||
		got[2].DismissedReason != "" {
		t.Fatalf("filled = %+v", got)
	}
	if got := findings.Fill(fs, idx, "01BOT", "lint", handle, same); got[0].Dismissed {
		t.Fatal("a dismissal of one check applied to another")
	}
	// The code on the flagged line changed, the line is gone, or nothing
	// can read it: the finding is open again. A dismissal with no line
	// applies whatever the code.
	changed := func(string, int) (string, bool) { return "\tw.Write(html.EscapeString(body))", true }
	gone := func(string, int) (string, bool) { return "", false }
	for name, lines := range map[string]findings.LineReader{"changed": changed, "gone": gone, "unread": nil} {
		if got := findings.Fill(fs, idx, "01BOT", "security", handle, lines); got[2].Dismissed || !got[0].Dismissed {
			t.Errorf("%s: filled = %+v", name, got)
		}
	}

	// What the script reads for a request's result.
	req := cirequests.CheckRequest{ID: "01REQ", IntegrationID: "01BOT"}
	if r := findings.ScriptResult(req, "security", checks.Result{}, false, idx, handle, nil); r.State != policyscript.CheckRequested {
		t.Fatalf("no result = %+v", r)
	}
	res := checks.Result{Outcome: checks.OutcomeFail, Labels: []string{}, Findings: fs, Summary: "1 high"}
	if r := findings.ScriptResult(req, "security", res, true, idx, handle, changed); r.Findings[2].Dismissed {
		t.Fatalf("a changed line stayed dismissed = %+v", r)
	}
	if r := findings.ScriptResult(req, "security", res, true, idx, handle, nil); r.State != policyscript.CheckDone || r.Outcome != "fail" ||
		!r.Findings[0].Dismissed || r.Labels != nil {
		t.Fatalf("done = %+v", r)
	}
	res.Outcome = checks.OutcomeError
	if r := findings.ScriptResult(req, "security", res, true, idx, handle, nil); r.State != policyscript.CheckError {
		t.Fatalf("error = %+v", r)
	}
	failed := req
	failed.State = cirequests.StateFailed
	if r := findings.ScriptResult(failed, "security", checks.Result{}, false, idx, handle, nil); r.State != policyscript.CheckError {
		t.Fatalf("a send that failed for good = %+v; want error", r)
	}
	req.ExpiredAt = now
	if r := findings.ScriptResult(req, "security", checks.Result{}, false, idx, handle, nil); r.State != policyscript.CheckError {
		t.Fatalf("expired with no result = %+v", r)
	}
	req.State = cirequests.StateCancelled
	if r := findings.ScriptResult(req, "security", res, true, idx, handle, nil); r.State != policyscript.CheckCancelled {
		t.Fatalf("cancelled = %+v", r)
	}

	if ok, err := s.Undismiss(ctx, k); !ok || err != nil {
		t.Fatalf("undismiss = %v %v", ok, err)
	}
	if ok, _ := s.Undismiss(ctx, k); ok {
		t.Fatal("second undismiss found one")
	}
}
